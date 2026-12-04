package wordpress

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const pairingProtocol = "artexseo-bridge/pair/1"

var pairingSite = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type PairingCode struct {
	Origin     string
	Identity   string
	Credential Credential
}

func ParsePairingCode(value string) (PairingCode, error) {
	value = strings.TrimSpace(value)
	if len(value) > 2048 {
		return PairingCode{}, ErrInvalid
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil || base64.RawURLEncoding.EncodeToString(raw) != value {
		return PairingCode{}, ErrInvalid
	}
	var code struct {
		Version  int    `json:"version"`
		Origin   string `json:"url"`
		Identity string `json:"identity"`
		Username string `json:"username"`
		Password string `json:"password"`
		Secret   string `json:"secret"`
	}
	if json.Unmarshal(raw, &code) != nil || code.Version != 1 || !validOrigin(code.Origin) || !ValidID(code.Identity) {
		return PairingCode{}, ErrInvalid
	}
	credential := Credential{Login: code.Username, Password: code.Password, Signing: code.Secret}
	if _, err := credential.signingKey(); err != nil {
		return PairingCode{}, err
	}
	return PairingCode{Origin: code.Origin, Identity: code.Identity, Credential: credential}, nil
}

func (c Connector) Pair(ctx context.Context, identity string) error {
	if !ValidID(identity) || !pairingSite.MatchString(c.site) {
		return ErrInvalid
	}
	issued := time.Now().Unix()
	body, err := json.Marshal(struct {
		Site      string `json:"site_id"`
		Identity  string `json:"identity"`
		Issued    int64  `json:"issued_at"`
		Signature string `json:"signature"`
	}{c.site, identity, issued, signature(c.key, pairingProtocol, c.site, identity, c.origin, strconv.FormatInt(issued, 10))})
	if err != nil {
		return ErrInvalid
	}
	var result struct {
		Site     string `json:"site_id"`
		Identity string `json:"remote_site_identity"`
	}
	_, err = c.request(ctx, http.MethodPost, "/artexseo/v3/pair", nil, body, &result)
	if err != nil {
		return fmt.Errorf("WordPress Bridge pairing failed: %w", err)
	}
	if result.Site != c.site || result.Identity != identity {
		return ErrIdentity
	}
	return nil
}
