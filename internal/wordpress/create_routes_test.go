package wordpress

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestWordPressCreateRouteRules(t *testing.T) {
	for _, tc := range []struct {
		path, permalink string
		rule            CreateRule
		allowed         bool
	}{
		{"/seo-article/", "/%postname%/", CreateRule{Prefix: "/", SlugPrefix: "seo"}, true},
		{"/guides/seo-article", "/guides/%postname%", CreateRule{Prefix: "/guides/", SlugPrefix: "seo"}, true},
		{"/guides/seo-article/", "/guides/%postname%/", CreateRule{Prefix: "/guides/", SlugPrefix: "seo"}, true},
		{"/guides/seo/", "/guides/%postname%/", CreateRule{Prefix: "/guides/", SlugPrefix: "seo"}, false},
		{"/guides/seo-article", "/guides/%postname%/", CreateRule{Prefix: "/guides/", SlugPrefix: "seo"}, false},
		{"/guides/nested/seo-article/", "/guides/%postname%/", CreateRule{Prefix: "/guides/", SlugPrefix: "seo"}, false},
		{"/guides-other/seo-article/", "/guides/%postname%/", CreateRule{Prefix: "/guides/", SlugPrefix: "seo"}, false},
		{"/guides/seo-article/", "/%category%/%postname%/", CreateRule{Prefix: "/guides/", SlugPrefix: "seo"}, false},
		{"/guides/seo-article/", "/guides/%postname%/", CreateRule{Prefix: "/guides", SlugPrefix: "seo"}, false},
		{"/guides/seo%2farticle/", "/guides/%postname%/", CreateRule{Prefix: "/guides/", SlugPrefix: "seo"}, false},
		{"/guides/seo-article/", "/guides/%postname%/", CreateRule{Prefix: "/guides/", SlugPrefix: "seo*"}, false},
	} {
		if got := tc.rule.Allows(tc.path, tc.permalink); got != tc.allowed {
			t.Errorf("%+v allows %s under %s: %t, want %t", tc.rule, tc.path, tc.permalink, got, tc.allowed)
		}
	}
}

func TestWordPressCreateRouteIdentityProof(t *testing.T) {
	const site, origin = "fixture", "https://site.example"
	const permalink, path = "/guides/%postname%/", "/guides/seo-article/"
	key := make([]byte, 32)
	enrolled := Identity{RemoteID: uuid.NewString(), UserID: 2}
	credential := Credential{"fixture", strings.Repeat("p", 24), base64.StdEncoding.EncodeToString(key)}
	for _, name := range []string{"Legacy", "Routes", "TamperedRules", "TamperedPermalink"} {
		t.Run(name, func(t *testing.T) {
			client, err := New(origin, site, credential, testTransport(func(r *http.Request) (*http.Response, error) {
				identity := ReleaseIdentity{Site: site, Origin: origin, Remote: enrolled.RemoteID, User: enrolled.UserID,
					Revision: Hash([]byte("capabilities")), Actions: []string{StageDraft, PublishDraft}}
				fields := []string{PublishContract, r.URL.Query().Get("challenge"), site, origin, enrolled.RemoteID, "2", identity.Revision,
					StageDraft + "," + PublishDraft}
				if name != "Legacy" {
					identity.Permalink = permalink
					identity.CreateRules = []CreateRule{{Prefix: "/guides/", SlugPrefix: "seo"}}
					fields = append(fields, CreateRoutesContract, permalink, "/guides/|seo")
				}
				if name == "TamperedRules" {
					identity.CreateRules[0].SlugPrefix = ""
				}
				if name == "TamperedPermalink" {
					identity.Permalink = "/guides/%postname%"
				}
				raw, err := json.Marshal(struct {
					ReleaseIdentity
					Proof string `json:"proof"`
				}{identity, signature(key, fields...)})
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(bytes.NewReader(raw))}, err
			}))
			if err != nil {
				t.Fatal(err)
			}
			id, err := client.GetReleaseIdentity(t.Context(), enrolled)
			if strings.HasPrefix(name, "Tampered") {
				if !errors.Is(err, ErrIdentity) {
					t.Fatalf("unsigned route data was accepted: %+v %v", id, err)
				}
			} else if err != nil || id.AllowsCreate(path) != (name == "Routes") {
				t.Fatalf("unexpected create capability: %+v %v", id, err)
			}
		})
	}
}
