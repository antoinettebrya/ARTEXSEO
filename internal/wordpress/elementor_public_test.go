package wordpress

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestElementorPublicReadbackChecksApprovedLinkAndRestoredLink(t *testing.T) {
	const origin = "https://editor.example"
	const route = "/page/"
	target := ElementorDeploymentTarget{ObjectID: 8, ObjectType: "page", DocumentType: "wp-page", Path: route}
	doc := ElementorDocument{Contract: ElementorDocumentContract, Engine: ElementorVerifiedVersion, DocumentType: target.DocumentType,
		ObjectID: target.ObjectID, ObjectType: target.ObjectType, AuthorID: 2, URL: origin + route, SourceHash: Hash([]byte("source")),
		Slots: []ElementorSlot{{Node: "abc1234", Field: "link", Kind: "button", Format: "link", Value: json.RawMessage(`"/prior/"`)}},
	}
	raw, err := json.Marshal(ElementorDeploymentPatch{ElementorDeploymentTarget: target,
		Edits: ElementorEdits{Contract: ElementorEditContract, SourceHash: doc.SourceHash,
			Changes: []ElementorEdit{{Node: "abc1234", Field: "link", Value: json.RawMessage(`"/next/"`)}}},
		ApprovedAttachmentIDs: []int64{},
	})
	if err != nil {
		t.Fatal(err)
	}
	apply := TemplateDeployment{Patch: string(raw)}
	var href string
	credential := Credential{"fixture", strings.Repeat("p", 24), base64.StdEncoding.EncodeToString(make([]byte, 32))}
	client, err := New(origin, "fixture", credential, testTransport(func(r *http.Request) (*http.Response, error) {
		markup := `<main>相同正文<div data-elementor-id="8"><div data-id="abc1234"><a class="elementor-button" href="` + href + `">固定链接文案</a></div></div></main>`
		return &http.Response{Request: r, StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(markup))}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		href       string
		applyOK    bool
		restoredOK bool
	}{{"/prior/", false, true}, {"/next/", true, false}, {"https://elsewhere.example/next/", false, false}} {
		href = test.href
		if actual := client.VerifyElementorPublicSlots(t.Context(), route, doc, apply, false); actual != test.applyOK {
			t.Errorf("href %s: apply verification=%v", href, actual)
		}
		if actual := client.VerifyElementorPublicSlots(t.Context(), route, doc, apply, true); actual != test.restoredOK {
			t.Errorf("href %s: restore verification=%v", href, actual)
		}
	}
}
