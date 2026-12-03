package wordpress

import (
	"encoding/json"
	"testing"
)

func TestElementorEditsBindFrozenDocumentAndApprovedSlots(t *testing.T) {
	src := Hash([]byte("source"))
	doc := ElementorDocument{Contract: ElementorDocumentContract, Engine: ElementorVerifiedVersion, DocumentType: "wp-page",
		ObjectID: 7, ObjectType: "page", AuthorID: 1, URL: "https://editor.example/docs/overview/", SourceHash: src,
		Slots: []ElementorSlot{
			{Node: "abcde", Kind: "image", Field: "image", Format: "media", Value: json.RawMessage("71")},
			{Node: "aa001", Kind: "button", Field: "link", Format: "link", Value: json.RawMessage(`"/"`)},
			{Node: "bcdec", Kind: "container", Field: "flex_direction", Format: "direction", Value: json.RawMessage(`"column"`)},
		},
	}
	if !doc.Valid("https://editor.example") || doc.Valid("https://other.example") {
		t.Fatal("native document origin was not enforced")
	}
	patch := ElementorEdits{Contract: ElementorEditContract, SourceHash: src, Changes: []ElementorEdit{
		{Node: "abcde", Field: "image", Value: json.RawMessage("81")},
		{Node: "aa001", Field: "link", Value: json.RawMessage(`"/guide/"`)},
		{Node: "bcdec", Field: "flex_direction", Value: json.RawMessage(`"row"`)},
	}}
	if !doc.AllowsEdits(patch, []int64{81}) || doc.AllowsEdits(patch, []int64{82}) {
		t.Fatal("the image replacement did not require an approved attachment")
	}
	patch.Changes[1].Value = json.RawMessage(`"//example.com/"`)
	if doc.AllowsEdits(patch, []int64{81}) {
		t.Fatal("an off-site link got through the native slot contract")
	}
	patch.Changes[1].Value = json.RawMessage(`"/guide/"`)
	patch.Changes = append(patch.Changes, patch.Changes[1])
	if doc.AllowsEdits(patch, []int64{81}) {
		t.Fatal("repeated edits to the same slot were accepted")
	}
	patch.Changes = patch.Changes[:3]
	patch.SourceHash = Hash([]byte("other"))
	if doc.AllowsEdits(patch, []int64{81}) {
		t.Fatal("an independently frozen document accepted another source digest")
	}
}
