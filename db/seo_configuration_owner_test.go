package db

import (
	"encoding/base64"
	"errors"
	"testing"

	"golang.org/x/crypto/argon2"
)

func TestWorkspaceConfigurationOwnerPreservesPersonalIdentity(t *testing.T) {
	d := seoModelTestDB(t, scratchDSN(t, "seo_workspace_owner"))
	ctx := t.Context()
	if err := d.MigrateSEOSharedTasks(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"workspace-policy", "workspace-other"} {
		if _, err := d.RegisterSEOSite(ctx, SEOSite{ID: id, Name: id, Origin: "https://" + id + ".example"}); err != nil {
			t.Fatal(err)
		}
	}
	var personal string
	const password = "test only: personal owner password"
	salt := []byte("0123456789abcdef")
	encode := base64.RawStdEncoding.EncodeToString
	hash := seoAccountHashPrefix + encode(salt) + "$" + encode(argon2.IDKey([]byte(password), salt, 2, 19*1024, 1, 32))
	if err := d.QueryRowContext(ctx, `INSERT INTO seo.accounts(id,login,password_hash,created_at)
VALUES(gen_random_uuid(),'personal-owner',$1,now()) RETURNING id`, hash).Scan(&personal); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at)
VALUES('workspace-policy',$1,'site_owner',now(),now())`, personal); err != nil {
		t.Fatal(err)
	}

	readOwner := func(site string, create, commit bool) (SEOBridgeMember, error) {
		tx, err := d.BeginSEOBridge(ctx, site, "")
		if err != nil {
			return SEOBridgeMember{}, err
		}
		defer tx.Close()
		owner, err := tx.WorkspaceConfigurationOwner(create)
		if err == nil && commit {
			err = tx.Commit()
		}
		return owner, err
	}
	preview, err := readOwner("workspace-policy", false, true)
	if err != nil || !preview.Operator() || preview.ID == personal {
		t.Fatalf("expected a distinct read-only configuration authority, got %+v, %v", preview, err)
	}
	if owner, err := readOwner("workspace-policy", true, false); err != nil || owner != preview {
		t.Fatalf("unexpected authority in the rolled back transaction: %+v, %v", owner, err)
	}
	var count int
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM seo.accounts WHERE id=$1`, preview.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("read or rollback persisted the managed account: %d, %v", count, err)
	}

	type attempt struct {
		owner SEOBridgeMember
		err   error
	}
	start := make(chan struct{})
	done := make(chan attempt, 2)
	for range 2 {
		go func() {
			<-start
			owner, err := readOwner("workspace-policy", true, true)
			done <- attempt{owner, err}
		}()
	}
	close(start)
	for range 2 {
		result := <-done
		if result.err != nil || result.owner != preview {
			t.Fatalf("concurrent configuration got %+v, %v; want %+v", result.owner, result.err, preview)
		}
	}
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM seo.account_events
WHERE site_id='workspace-policy' AND subject_id=$1 AND event_type='owner_bootstrapped' AND actor_id IS NULL`, preview.ID).
		Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected one managed-authority event, got %d, %v", count, err)
	}
	if other, err := readOwner("workspace-other", false, true); err != nil || other.ID == preview.ID {
		t.Fatalf("configuration authority crossed site boundary: %+v, %v", other, err)
	}
	if _, err := d.LoginSEOMember(ctx, seoWorkspaceConfigLoginPrefix+preview.ID, password); !errors.Is(err, ErrSEOMemberLogin) {
		t.Fatalf("managed actor received a login session: %v", err)
	}
	fixtureSession := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	key, _ := seoMemberSessionHash(fixtureSession)
	if _, err := d.ExecContext(ctx, `INSERT INTO seo.account_sessions(token_hash,account_id,auth_version,created_at,expires_at)
VALUES($1,$2,1,now(),now()+interval '1 hour')`, key, preview.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ResolveSEOMember(ctx, fixtureSession); !errors.Is(err, ErrSEOMemberLogin) {
		t.Fatalf("managed actor was resolved as a personal session: %v", err)
	}
	personalToken, err := d.LoginSEOMember(ctx, "personal-owner", password)
	if err != nil {
		t.Fatalf("existing personal login changed: %v", err)
	}
	if member, err := d.ResolveSEOMember(ctx, personalToken); err != nil || member.ID != personal {
		t.Fatalf("existing personal session changed: %+v, %v", member, err)
	}
	if _, err := d.ExecContext(ctx, `UPDATE seo.site_memberships SET revoked_at=now() WHERE site_id='workspace-policy' AND account_id=$1`, preview.ID); err != nil {
		t.Fatal(err)
	}
	for _, create := range []bool{false, true} {
		if _, err := readOwner("workspace-policy", create, false); !errors.Is(err, ErrSEOBridgeDenied) {
			t.Fatalf("revoked configured account was reused, create=%t: %v", create, err)
		}
	}
}
