package db

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

var (
	ErrSEOMemberLogin     = errors.New("invalid site member credentials or session")
	seoMemberLoginPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._@+\-]{2,127}$`)
)

// These are the existing site-account password and session formats.
const (
	seoAccountHashPrefix = "$argon2id$v=19$m=19456,t=2,p=1$"
	SEOMemberSessionTTL  = 12 * time.Hour
)

type SEOMember struct {
	ID, Login string
}

func NormalizeSEOMemberLogin(login string) (string, bool) {
	login = strings.ToLower(strings.TrimSpace(login))
	return login, seoMemberLoginPattern.MatchString(login)
}

func checkSEOMemberPassword(password, hash string) bool {
	count := utf8.RuneCountInString(password)
	if len(password) > 512 || !utf8.ValidString(password) || count < 15 || count > 128 ||
		strings.TrimSpace(password) == "" || strings.ContainsAny(password, "\x00\r\n") {
		return false
	}
	fields, prefix := strings.CutPrefix(hash, seoAccountHashPrefix)
	saltText, keyText, split := strings.Cut(fields, "$")
	decode := base64.RawStdEncoding.Strict().DecodeString
	salt, saltErr := decode(saltText)
	key, keyErr := decode(keyText)
	valid := prefix && split && saltErr == nil && keyErr == nil && len(salt) == 16 && len(key) == 32
	if !valid {
		salt, key = make([]byte, 16), make([]byte, 32)
	}
	computed := argon2.IDKey([]byte(password), salt, 2, 19*1024, 1, 32)
	return subtle.ConstantTimeCompare(computed, key) == 1 && valid
}

func seoMemberSessionHash(token string) (string, bool) {
	if len(token) != 43 {
		return "", false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) != 32 {
		return "", false
	}
	return seoDigest(raw), true
}

// AllowSEOMemberLogin uses the existing database-backed login throttles so
// attempts remain bounded across app instances and restarts.
func (d *DB) AllowSEOMemberLogin(ctx context.Context, remote, login string) (bool, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	allow := func(scope string, maximum int) (bool, error) {
		var attempts int
		err := tx.QueryRowContext(ctx, `INSERT INTO seo.account_login_limits AS bucket(scope_hash,attempts,expires_at)
VALUES ($1,1,now()+INTERVAL '1 minute')
ON CONFLICT (scope_hash) DO UPDATE SET
 attempts=CASE WHEN bucket.expires_at<=now() THEN 1 ELSE bucket.attempts+1 END,
 expires_at=CASE WHEN bucket.expires_at<=now() THEN EXCLUDED.expires_at ELSE bucket.expires_at END
WHERE bucket.expires_at<=now() OR bucket.attempts<$2 RETURNING attempts`, seoDigest([]byte(scope)), maximum).Scan(&attempts)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	}
	ip, err := allow("remote:"+remote, 90)
	if err != nil || !ip {
		return false, err
	}
	name, err := allow("login:"+login, 8)
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM seo.account_login_limits WHERE scope_hash IN
(SELECT scope_hash FROM seo.account_login_limits WHERE expires_at<now()-INTERVAL '1 minute'
 ORDER BY expires_at LIMIT 32 FOR UPDATE SKIP LOCKED)`); err != nil {
		return false, err
	}
	return name, tx.Commit()
}

func (d *DB) LoginSEOMember(ctx context.Context, login, password string) (string, error) {
	var id, hash, status string
	var version int64
	err := d.QueryRowContext(ctx, `SELECT id, password_hash, status, auth_version FROM seo.accounts WHERE login=$1`, login).
		Scan(&id, &hash, &status, &version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if !checkSEOMemberPassword(password, hash) || status != "active" {
		return "", ErrSEOMemberLogin
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, `UPDATE seo.accounts SET last_login_at=now()
WHERE id=$1 AND auth_version=$2 AND password_hash=$3 AND status='active' RETURNING id`, id, version, hash).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrSEOMemberLogin
		}
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO seo.account_sessions(token_hash,account_id,auth_version,created_at,expires_at)
VALUES ($1,$2,$3,now(),now()+$4*INTERVAL '1 second')`, seoDigest(raw[:]), id, version, int(SEOMemberSessionTTL.Seconds())); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), tx.Commit()
}

func (d *DB) ResolveSEOMember(ctx context.Context, token string) (SEOMember, error) {
	var member SEOMember
	hash, valid := seoMemberSessionHash(token)
	if !valid {
		return member, ErrSEOMemberLogin
	}
	err := d.QueryRowContext(ctx, `SELECT a.id,a.login FROM seo.accounts a JOIN seo.account_sessions s ON s.account_id=a.id
WHERE s.token_hash=$1 AND a.status='active' AND s.auth_version=a.auth_version
AND s.revoked_at IS NULL AND s.expires_at>now()`, hash).Scan(&member.ID, &member.Login)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrSEOMemberLogin
	}
	return member, err
}

func (d *DB) LogoutSEOMember(ctx context.Context, token string) error {
	hash, valid := seoMemberSessionHash(token)
	if !valid {
		return nil
	}
	_, err := d.ExecContext(ctx, `UPDATE seo.account_sessions SET revoked_at=now() WHERE token_hash=$1 AND revoked_at IS NULL`, hash)
	return err
}
