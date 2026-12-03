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

func TestElementorPublicCSSUsesExactVersionedResource(t *testing.T) {
	const origin = "https://editor.example"
	const route = "/page/"
	const cssPath = "/wp-content/uploads/elementor/css/post-8.css"
	const version = "ver=1.2-cache&build=ab-C"
	target := ElementorDeploymentTarget{ObjectID: 8, ObjectType: "page", DocumentType: "wp-page", Path: route}
	doc := ElementorDocument{Contract: ElementorDocumentContract, Engine: ElementorVerifiedVersion, DocumentType: target.DocumentType,
		ObjectID: target.ObjectID, ObjectType: target.ObjectType, AuthorID: 2, URL: origin + route, SourceHash: Hash([]byte("source")),
		Slots: []ElementorSlot{{Node: "abc1234", Field: "flex_direction", Kind: "container", Format: "direction", Value: json.RawMessage(`"column"`)}},
	}
	raw, err := json.Marshal(ElementorDeploymentPatch{ElementorDeploymentTarget: target,
		Edits: ElementorEdits{Contract: ElementorEditContract, SourceHash: doc.SourceHash,
			Changes: []ElementorEdit{{Node: "abc1234", Field: "flex_direction", Value: json.RawMessage(`"row"`)}}},
		ApprovedAttachmentIDs: []int64{},
	})
	if err != nil {
		t.Fatal(err)
	}
	apply := TemplateDeployment{Patch: string(raw)}
	var query, href string
	var deliveryUnknown bool
	direction := "column"
	calls := 0
	cred := Credential{"fixture", strings.Repeat("p", 24), base64.StdEncoding.EncodeToString(make([]byte, 32))}
	client, err := New(origin, "fixture", cred, testTransport(func(r *http.Request) (*http.Response, error) {
		mime, markup := "text/html", `<link rel="stylesheet" id="elementor-post-8-css" href="`+href+
			`"><main><div data-elementor-id="8"><div data-id="abc1234">正文保持</div></div></main>`
		status := http.StatusOK
		if r.URL.Path == cssPath {
			calls++
			query = r.URL.RawQuery
			mime = "text/css"
			// The unversioned cache entry is already fresh throughout the test.
			v := "row"
			if query == version {
				v = direction
			}
			markup = ".elementor-8 .elementor-element.elementor-element-abc1234{--flex-direction:" + v + ";}"
			if deliveryUnknown {
				status = http.StatusServiceUnavailable
			}
		}
		return &http.Response{Request: r, StatusCode: status, Header: http.Header{"Content-Type": {mime}}, Body: io.NopCloser(strings.NewReader(markup))}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	href = cssPath + "?ver=1.2-cache&amp;build=ab-C"
	if match, readable := client.CheckElementorPublicSlots(t.Context(), route, doc, apply, false); match || !readable || query != version || calls != 1 {
		t.Fatalf("the versioned stale CSS was not independently evaluated: matched=%v readable=%v query=%q calls=%d", match, readable, query, calls)
	}
	direction = "row"
	if match, readable := client.CheckElementorPublicSlots(t.Context(), route, doc, apply, false); !match || !readable || query != version || calls != 2 {
		t.Fatalf("the exact fresh CSS did not verify: matched=%v readable=%v query=%q calls=%d", match, readable, query, calls)
	}
	deliveryUnknown = true
	if match, readable := client.CheckElementorPublicSlots(t.Context(), route, doc, apply, false); match || readable {
		t.Fatalf("HTTP 503 must be classified as unreadable: matched=%v readable=%v", match, readable)
	}
	href = "https://unapproved.example" + cssPath + "?ver=1"
	if match, _ := client.CheckElementorPublicSlots(t.Context(), route, doc, apply, false); match || calls != 3 {
		t.Fatalf("the off-origin reference was fetched: matched=%v calls=%d", match, calls)
	}
}
