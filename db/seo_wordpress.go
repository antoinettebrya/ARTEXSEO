package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

var (
	ErrSEOBridgeDenied = errors.New("WordPress action requires a current personal site permission")
	ErrSEOBridgeState  = errors.New("WordPress connection, approval, or execution state has changed")
)

type SEOBridgeTx struct {
	q    *sql.Tx
	ctx  context.Context
	Site SEOConsoleSite
}

func (d *DB) BeginSEOBridge(ctx context.Context, site, account string) (*SEOBridgeTx, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	// Serialize connection changes, approvals and dispatch at the existing site
	// boundary. The approval and task locks also protect against other callers.
	var id string
	err = tx.QueryRowContext(ctx, "SELECT id FROM seo.sites WHERE id=$1 FOR UPDATE", site).Scan(&id)
	if err == nil {
		var scope SEOConsoleSite
		scope, err = readSEOConsoleSite(ctx, tx, site, account)
		if err == nil {
			return &SEOBridgeTx{tx, ctx, scope}, nil
		}
	}
	tx.Rollback()
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrSEOTaskNotFound
	}
	return nil, err
}

func (x *SEOBridgeTx) Close()        { x.q.Rollback() }
func (x *SEOBridgeTx) Commit() error { return x.q.Commit() }

func (x *SEOBridgeTx) Clock() (time.Time, error) {
	var now time.Time
	err := x.q.QueryRowContext(x.ctx, "SELECT clock_timestamp()").Scan(&now)
	return now.UTC(), err
}

type SEOBridgeMember struct {
	ID       string
	Role     string
	Revision int
}

func (m SEOBridgeMember) Operator() bool { return m.Role == "site_owner" }
func (m SEOBridgeMember) Reviewer() bool { return m.Operator() || m.Role == "seo_approver" }

func (x *SEOBridgeTx) Member(account, token string) (SEOBridgeMember, error) {
	var m SEOBridgeMember
	key, ok := seoMemberSessionHash(token)
	if account == "" || !ok {
		return m, ErrSEOBridgeDenied
	}
	err := x.q.QueryRowContext(x.ctx, `SELECT a.id,m.role,m.revision
FROM seo.site_memberships m JOIN seo.accounts a ON a.id=m.account_id
JOIN seo.account_sessions s ON s.account_id=a.id AND s.auth_version=a.auth_version
WHERE m.site_id=$1 AND a.id=$2 AND s.token_hash=$3 AND m.revoked_at IS NULL AND a.status='active'
AND s.revoked_at IS NULL AND s.expires_at>clock_timestamp() FOR SHARE OF m,a,s`, x.Site.ID, account, key).Scan(&m.ID, &m.Role, &m.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrSEOBridgeDenied
	}
	return m, err
}

type SEOBridgeConnection struct {
	ID          string            `json:"connection_id"`
	Site        string            `json:"site_id"`
	Origin      string            `json:"origin"`
	Remote      string            `json:"remote_site_identity"`
	Revision    int               `json:"revision"`
	Status      string            `json:"status"`
	Version2    bool              `json:"version_2"`
	Enrolled    time.Time         `json:"enrolled_at"`
	Verified    time.Time         `json:"verified_at"`
	ProfileHash string            `json:"profile_hash"`
	Profile     wordpress.Profile `json:"profile"`
	sealed      string
}

func (c SEOBridgeConnection) secretScope() string {
	return "seo.cms_connections.credential:" + c.Site + ":" + c.ID + ":" + c.Remote
}

func (c SEOBridgeConnection) Credential() (wordpress.Credential, error) {
	var credential wordpress.Credential
	box := activeSecretBox.Load()
	if box == nil || !c.Version2 || !isEncrypted(c.sealed) {
		return credential, ErrSEOBridgeState
	}
	raw, err := box.decrypt(c.secretScope(), c.sealed)
	if err != nil || json.Unmarshal([]byte(raw), &credential) != nil {
		return credential, ErrSEOBridgeState
	}
	return credential, nil
}

func (x *SEOBridgeTx) Connection(id string) (SEOBridgeConnection, error) {
	var c SEOBridgeConnection
	var profile, sealed []byte
	err := x.q.QueryRowContext(x.ctx, `SELECT c.id,c.site_id,c.canonical_origin,c.remote_identity,c.revision,c.status,
c.bridge_v2,c.enrolled_at,p.verified_at,p.profile_hash,p.profile,c.credential
FROM seo.cms_connections c JOIN seo.cms_capabilities p ON (p.site_id,p.connection_id,p.revision)=(c.site_id,c.id,c.revision)
WHERE c.site_id=$1 AND (CASE WHEN $2='' THEN c.is_current ELSE c.id::text=$2 END)`, x.Site.ID, id).
		Scan(&c.ID, &c.Site, &c.Origin, &c.Remote, &c.Revision, &c.Status, &c.Version2, &c.Enrolled, &c.Verified, &c.ProfileHash, &profile, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrSEOTaskNotFound
	}
	if err == nil {
		err = json.Unmarshal(profile, &c.Profile)
		c.sealed = string(sealed)
	}
	return c, err
}

func (x *SEOBridgeTx) SaveConnection(profile wordpress.Profile, credential wordpress.Credential) (SEOBridgeConnection, error) {
	current, err := x.Connection("")
	if err != nil && !errors.Is(err, ErrSEOTaskNotFound) {
		return current, err
	}
	now, err := x.Clock()
	if err != nil {
		return current, err
	}
	id := profile.Identity
	if x.Site.Status != "active" || id.Origin != x.Site.Origin || id.Site != x.Site.ID || !wordpress.ValidID(id.RemoteID) {
		return current, ErrSEOBridgeState
	}
	c := current
	isNew := c.ID == "" || c.Remote != id.RemoteID
	if isNew {
		c = SEOBridgeConnection{ID: uuid.NewString(), Site: x.Site.ID, Origin: x.Site.Origin,
			Remote: id.RemoteID, Enrolled: now}
		if current.ID != "" {
			if current.Status != "disabled" {
				return current, ErrSEOBridgeState
			}
			if _, err = x.q.ExecContext(x.ctx, `UPDATE seo.cms_connections SET is_current=false WHERE site_id=$1 AND id=$2`, c.Site, current.ID); err != nil {
				return c, err
			}
			if err := x.closeSEOPageSearchObservations("object_identity_changed", "o.connection_id=$3", current.ID); err != nil {
				return c, err
			}
		}
	} else if c.Version2 && c.Profile.Identity.UserID != id.UserID {
		// A different service user is a fresh authority and must not inherit
		// approved work or lose visibility of receipts owned by the old user.
		return c, ErrSEOBridgeState
	}
	if !isNew && !c.Version2 && c.Profile.Identity.UserID != 0 && c.Profile.Identity.UserID != id.UserID {
		return c, ErrSEOBridgeState
	}
	c.Revision++
	c.Status, c.Verified, c.ProfileHash, c.Profile, c.Version2 = "verified", now, wordpress.Digest(profile), profile, true
	box := activeSecretBox.Load()
	if box == nil {
		return c, ErrSEOBridgeState
	}
	plain, err := json.Marshal(credential)
	if err != nil {
		return c, err
	}
	c.sealed, err = box.encrypt(c.secretScope(), string(plain))
	if err != nil {
		return c, err
	}
	if isNew {
		_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.cms_connections(site_id,id,canonical_origin,remote_identity,revision,status,credential,bridge_v2,enrolled_at)
VALUES($1,$2,$3,$4,$5,'verified',$6,true,$7)`, c.Site, c.ID, c.Origin, c.Remote, c.Revision, []byte(c.sealed), c.Enrolled)
	} else {
		_, err = x.q.ExecContext(x.ctx, `UPDATE seo.cms_connections SET revision=$3,credential=$4,status='verified',bridge_v2=true
WHERE site_id=$1 AND id=$2`, c.Site, c.ID, c.Revision, []byte(c.sealed))
	}
	if err != nil {
		var sqlState interface{ SQLState() string }
		if errors.As(err, &sqlState) && sqlState.SQLState() == "23505" {
			err = ErrSEOBridgeState
		}
		return c, err
	}
	raw, _ := json.Marshal(profile)
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.cms_capabilities(site_id,connection_id,remote_identity,revision,profile_hash,verified_at,profile)
VALUES($1,$2,$3,$4,$5,$6,$7)`, c.Site, c.ID, c.Remote, c.Revision, c.ProfileHash, now, string(raw))
	return c, err
}

func (x *SEOBridgeTx) DisableConnection() error {
	_, err := x.q.ExecContext(x.ctx, `UPDATE seo.cms_connections SET status='disabled' WHERE site_id=$1 AND is_current`, x.Site.ID)
	return err
}

type SEOBridgeObject struct {
	Kind   string `json:"remote_object_type"`
	ID     int64  `json:"remote_object_id"`
	Path   string `json:"source_path"`
	PageID string `json:"page_id,omitempty"`
}

func (x *SEOBridgeTx) Object(c SEOBridgeConnection, path string) (SEOBridgeObject, error) {
	var out SEOBridgeObject
	err := x.q.QueryRowContext(x.ctx, `SELECT object_type,remote_object_id,source_path,COALESCE(page_id,'') FROM seo.cms_objects
WHERE site_id=$1 AND connection_id=$2 AND source_path=$3 AND object_type IN ('post','page')`, x.Site.ID, c.ID, path).
		Scan(&out.Kind, &out.ID, &out.Path, &out.PageID)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrSEOTaskNotFound
	}
	return out, err
}

// RememberObject records an immutable mapping and version. No raw remote
// fields or credentials are surfaced from this ledger.
func (x *SEOBridgeTx) RememberObject(c SEOBridgeConnection, object SEOBridgeObject, remote wordpress.Object, revision int64) error {
	if err := x.rememberObjectMapping(c, object); err != nil || remote.Version() == "" {
		return err
	}
	record, _ := json.Marshal(map[string]string{"remote_version": remote.Version(), "status": remote.Status,
		"fields_hash": wordpress.FieldsHash(remote.Values())})
	_, err := x.q.ExecContext(x.ctx, `INSERT INTO seo.cms_object_versions
(site_id,connection_id,object_type,remote_object_id,remote_version,remote_modified_gmt,remote_revision_id,observed_at,record)
VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,0),clock_timestamp(),$8) ON CONFLICT DO NOTHING`, c.Site, c.ID, object.Kind,
		object.ID, wordpress.Digest([]string{remote.Version(), wordpress.FieldsHash(remote.Values())}), remote.Modified, revision, string(record))
	return err
}

func (x *SEOBridgeTx) rememberObjectMapping(c SEOBridgeConnection, object SEOBridgeObject) error {
	_, err := x.q.ExecContext(x.ctx, `INSERT INTO seo.cms_objects
(site_id,connection_id,remote_identity,object_type,remote_object_id,source_path,page_id,created_at)
VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,''),clock_timestamp()) ON CONFLICT DO NOTHING`,
		c.Site, c.ID, c.Remote, object.Kind, object.ID, object.Path, object.PageID)
	if err != nil {
		return err
	}
	var path string
	err = x.q.QueryRowContext(x.ctx, `SELECT source_path FROM seo.cms_objects
WHERE (site_id,connection_id,object_type,remote_object_id)=($1,$2,$3,$4)`, c.Site, c.ID, object.Kind, object.ID).Scan(&path)
	if errors.Is(err, sql.ErrNoRows) || err == nil && path != object.Path {
		return ErrSEOBridgeState
	}
	return err
}

// The SEO ledger is optional when the shared core first boots. Older Bridge
// credentials are historical ciphertext and must be re-verified and rotated.
func checkWordPressSealedCredential(ctx context.Context, conn *sql.Conn, box *secretBox) (bool, error) {
	var exists bool
	if err := conn.QueryRowContext(ctx, `SELECT to_regclass('seo.cms_connections') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return false, err
	}
	var c SEOBridgeConnection
	var sealed []byte
	err := conn.QueryRowContext(ctx, `SELECT site_id,id,remote_identity,credential FROM seo.cms_connections
WHERE substring(credential FROM 1 FOR 7)=convert_to('enc:v1:','UTF8') LIMIT 1`).
		Scan(&c.Site, &c.ID, &c.Remote, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err == nil && box != nil {
		_, err = box.decrypt(c.secretScope(), string(sealed))
	}
	return err == nil, err
}

func (x *SEOBridgeTx) CheckNewDraftPath(path string) error {
	if slices.Contains(x.Site.Paths, path) {
		return ErrSEOBridgeState
	}
	var occupied bool
	err := x.q.QueryRowContext(x.ctx, `SELECT EXISTS (SELECT 1 FROM seo.pages WHERE site_id=$1 AND url_key=$2)`,
		x.Site.ID, path).Scan(&occupied)
	if err == nil && occupied {
		err = ErrSEOBridgeState
	}
	return err
}
