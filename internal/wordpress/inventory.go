package wordpress

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const InventoryContract = "WordPressInventory@1"

type InventoryCursor struct {
	AfterID       int64  `json:"after_id"`
	ThroughID     int64  `json:"through_id"`
	ModifiedSince string `json:"modified_since"`
	SnapshotAt    string `json:"snapshot_at"`
}

type InventoryItem struct {
	ID         int64  `json:"id"`
	Kind       string `json:"object_type"`
	Author     int64  `json:"author_id"`
	Status     string `json:"status"`
	URL        string `json:"url"`
	Path       string `json:"path"`
	Title      string `json:"title"`
	Modified   string `json:"modified_at"`
	Version    string `json:"version"`
	Format     string `json:"body_format"`
	Capability string `json:"capability"`
}

type InventoryPage struct {
	Items      []InventoryItem  `json:"items"`
	Next       *InventoryCursor `json:"next"`
	Complete   bool             `json:"complete"`
	SnapshotAt string           `json:"snapshot_at"`
}

func validInventoryTime(value string) bool {
	parsed, err := time.Parse(time.RFC3339, value)
	return err == nil && parsed.UTC().Format(time.RFC3339) == value
}

// ReadInventory returns a signed keyset page bounded by an object ID and a
// modification watermark. Use SnapshotAt as the inclusive lower bound of the
// next incremental scan. Run full scans periodically to discover removals.
func (c Connector) ReadInventory(ctx context.Context, id ReleaseIdentity, cursor InventoryCursor, limit int) (InventoryPage, error) {
	var out InventoryPage
	if id.Site != c.site || id.Origin != c.origin || !ValidID(id.Remote) || !ValidHash(id.Revision) ||
		id.Inventory != InventoryContract || limit < 1 || limit > 50 || cursor.AfterID < 0 || cursor.ThroughID < cursor.AfterID ||
		cursor.ModifiedSince != "" && !validInventoryTime(cursor.ModifiedSince) ||
		cursor.SnapshotAt == "" && (cursor.AfterID != 0 || cursor.ThroughID != 0) ||
		cursor.SnapshotAt != "" && (!validInventoryTime(cursor.SnapshotAt) || cursor.AfterID == 0 || cursor.ThroughID == 0) {
		return out, ErrInvalid
	}
	nonce := uuid.NewString()
	until := strconv.FormatInt(time.Now().Add(8*time.Second).UnixMilli(), 10)
	after, through, limitText := strconv.FormatInt(cursor.AfterID, 10), strconv.FormatInt(cursor.ThroughID, 10), strconv.Itoa(limit)
	query := url.Values{"challenge": {nonce}, "expires_ms": {until}, "after_id": {after}, "through_id": {through},
		"modified_since": {cursor.ModifiedSince}, "snapshot_at": {cursor.SnapshotAt}, "limit": {limitText},
		"proof": {signature(c.key, InventoryContract, "request", nonce, until, id.Site, id.Remote, id.Revision,
			after, through, cursor.ModifiedSince, cursor.SnapshotAt, limitText)}}
	var response struct {
		Payload string `json:"payload"`
		Proof   string `json:"proof"`
	}
	if _, err := c.request(ctx, http.MethodGet, "/artexseo/v3/inventory", query, nil, &response); err != nil {
		return out, err
	}
	expected := signature(c.key, InventoryContract, "response", nonce, id.Site, id.Remote, id.Revision, Hash([]byte(response.Payload)))
	if !hmac.Equal([]byte(expected), []byte(response.Proof)) || json.Unmarshal([]byte(response.Payload), &out) != nil ||
		!validInventoryTime(out.SnapshotAt) || cursor.SnapshotAt != "" && cursor.SnapshotAt != out.SnapshotAt ||
		out.Complete != (out.Next == nil) || len(out.Items) > limit {
		return InventoryPage{}, ErrIdentity
	}
	last := cursor.AfterID
	for _, item := range out.Items {
		if item.ID <= last || cursor.ThroughID > 0 && item.ID > cursor.ThroughID ||
			!validManagedKind(item.Kind) || item.Status != "publish" || item.Author < 0 ||
			!ValidHash(item.Version) || !validInventoryTime(item.Modified) || item.Modified >= out.SnapshotAt {
			return InventoryPage{}, ErrIdentity
		}
		if item.Path != "" && (!strings.HasPrefix(item.Path, "/") || !c.MatchesPath(item.URL, item.Path)) ||
			item.Capability == "managed_update" && (!ValidReleasePath(item.Path) || !id.AllowsManagedUpdate(item.Kind, item.Path, false, false)) {
			return InventoryPage{}, ErrIdentity
		}
		last = item.ID
	}
	if next := out.Next; next != nil && (len(out.Items) != limit || next.AfterID != last || next.ThroughID <= last ||
		next.SnapshotAt != out.SnapshotAt || next.ModifiedSince != cursor.ModifiedSince || cursor.ThroughID > 0 && cursor.ThroughID != next.ThroughID) {
		return InventoryPage{}, ErrIdentity
	}
	return out, nil
}
