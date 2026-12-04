package wordpress

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func TestWordPressPairing(t *testing.T) {
	const origin, site, identity = "https://wordpress.example", "example-site", "c8804a70-1dd7-4056-8bcb-7be64adc8048"
	secret := base64.StdEncoding.EncodeToString(make([]byte, 32))
	code := map[string]any{"version": 1, "url": origin, "identity": identity,
		"username": "artexseo-fixture", "password": strings.Repeat("p", 24), "secret": secret}
	encode := func() string {
		raw, err := json.Marshal(code)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	parsed, err := ParsePairingCode("\n" + encode() + " ")
	if err != nil || parsed.Identity != identity || parsed.Origin != origin {
		t.Fatalf("could not parse the connection code: %v", err)
	}
	code["url"] = "https://127.0.0.1"
	if _, err := ParsePairingCode(encode()); !errors.Is(err, ErrInvalid) {
		t.Fatal("pairing code accepted a loopback origin")
	}
	code["url"], code["version"] = origin, 2
	if _, err := ParsePairingCode(encode()); !errors.Is(err, ErrInvalid) {
		t.Fatal("pairing code accepted an unknown version")
	}
	for _, tc := range []struct {
		name   string
		status int
		remote string
		want   error
	}{
		{"matching response", http.StatusOK, identity, nil},
		{"mismatched installation", http.StatusOK, "other", ErrIdentity},
		{"already bound elsewhere", http.StatusConflict, "", ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := New(origin, site, parsed.Credential, testTransport(func(r *http.Request) (*http.Response, error) {
				login, password, ok := r.BasicAuth()
				if r.Method != http.MethodPost || r.URL.String() != origin+"/wp-json/artexseo/v3/pair" ||
					!ok || login != parsed.Credential.Login || password != parsed.Credential.Password {
					t.Fatal("unexpected connection request")
				}
				var body struct {
					Site      string `json:"site_id"`
					Identity  string `json:"identity"`
					Issued    int64  `json:"issued_at"`
					Signature string `json:"signature"`
				}
				if json.NewDecoder(r.Body).Decode(&body) != nil || body.Site != site || body.Identity != identity ||
					body.Signature != signature(make([]byte, 32), pairingProtocol, site, identity, origin, strconv.FormatInt(body.Issued, 10)) {
					t.Fatal("connection request did not sign the exact binding")
				}
				reply, _ := json.Marshal(map[string]string{"site_id": site, "remote_site_identity": tc.remote})
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(string(reply)))}, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			if err := client.Pair(t.Context(), parsed.Identity); !errors.Is(err, tc.want) {
				t.Fatalf("pairing error %v, want %v", err, tc.want)
			}
		})
	}
}
