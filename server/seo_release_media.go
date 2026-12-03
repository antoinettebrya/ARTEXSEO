package server

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/seoimage"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/google/uuid"
)

var errWPMediaPending = errors.New("wordpress_media_pending")

func (s *Server) importSEOReleaseMedia(ctx context.Context, tx *db.SEOReleaseTx, connection db.SEOBridgeConnection,
	client wordpress.Connector, identity wordpress.ReleaseIdentity, approval *db.SEOAutonomousApproval, token string,
	pilot wpReleasePilot) (map[string]seoimage.Attachment, *wordpress.ReleaseMedia, error) {
	manifest := approval.ImageManifest
	if manifest == nil || !wordpress.ValidHash(approval.ImageManifestHash) || identity.Media != wordpress.MediaContract {
		return nil, nil, wordpress.ErrUnsupported
	}
	run := tx.Run()
	if manifest.Site != run.SiteID || manifest.Task != run.TaskID || manifest.Path != run.TargetPath || manifest.Admission != run.TopicAdmission {
		return nil, nil, db.ErrSEOReleaseAuthority
	}
	attachments := make(map[string]seoimage.Attachment, len(manifest.Images))
	media := &wordpress.ReleaseMedia{Manifest: approval.ImageManifestHash, Operations: make([]string, 0, len(manifest.Images))}
	for _, approved := range manifest.Images {
		asset, err := tx.MediaAsset(approved)
		if err != nil {
			return nil, nil, err
		}
		id := uuid.NewSHA1(uuid.NameSpaceOID, []byte("artexseo-media/"+manifest.Site+"/"+manifest.Task+"/"+approval.ID+"/"+asset.ID)).String()
		cmd := wordpress.MediaCommand{
			Contract: wordpress.MediaContract, ID: id, Site: manifest.Site, Remote: connection.Remote,
			Connection: connection.ID, ConnectionRevision: connection.Revision, Capability: identity.Revision,
			Task: manifest.Task, Admission: manifest.Admission, Approval: approval.ID, ApprovalVersion: approval.Version, Path: manifest.Path,
			Manifest: media.Manifest, Asset: asset.ID, SHA256: asset.SHA256, Width: asset.Width, Height: asset.Height,
			Alt: approved.Plan.Alt, Data: asset.Data,
		}
		receipt, err := importSEOReleaseAsset(ctx, tx, client, cmd, token, minTime(approval.ExpiresAt, pilot.Expires))
		if err != nil {
			return nil, nil, err
		}
		attachments[approved.Plan.ID] = seoimage.Attachment{ID: receipt.AttachmentID, URL: receipt.URL}
		media.Operations = append(media.Operations, id)
	}
	sort.Strings(media.Operations)
	return attachments, media, nil
}

func importSEOReleaseAsset(ctx context.Context, tx *db.SEOReleaseTx, client wordpress.Connector, cmd wordpress.MediaCommand,
	token string, authorityEnd time.Time) (wordpress.MediaReceipt, error) {
	var receipt wordpress.MediaReceipt
	raw, err := json.Marshal(cmd)
	if err != nil {
		return receipt, err
	}
	persisted, err := tx.ImportedMedia(cmd, raw)
	if err != nil {
		return receipt, err
	}
	if persisted != nil {
		receipt = *persisted
	} else {
		receipt, err = client.LookupMedia(ctx, cmd.ID)
		if errors.Is(err, wordpress.ErrAbsent) {
			issued, clockErr := tx.Clock()
			if clockErr != nil {
				return receipt, clockErr
			}
			deadline := minTime(issued.Add(7*time.Second), authorityEnd)
			if end, ok := ctx.Deadline(); ok {
				deadline = minTime(deadline, end)
			}
			if !deadline.After(issued.Add(time.Second)) {
				return receipt, db.ErrSEOReleaseAuthority
			}
			sendCtx, cancel := context.WithDeadline(ctx, deadline)
			sendErr := client.SendMedia(sendCtx, cmd, raw, token, issued, deadline)
			cancel()
			if sendErr != nil && !wpReleaseTemporary(sendErr) {
				return receipt, sendErr
			}
			// The durable remote operation is the recovery key even when
			// a bridge response or the enclosing local transaction was lost.
			receipt, err = client.LookupMedia(ctx, cmd.ID)
			if errors.Is(err, wordpress.ErrAbsent) {
				return receipt, errWPMediaPending
			}
		}
		if err != nil {
			return receipt, err
		}
	}
	if !receipt.BoundTo(cmd, raw) {
		return receipt, wordpress.ErrConflict
	}
	if !receipt.Matches(cmd, raw) {
		return receipt, errWPMediaPending
	}
	if err := client.VerifyImportedMedia(ctx, receipt); err != nil {
		return receipt, err
	}
	if persisted == nil {
		err = tx.RememberImportedMedia(cmd, raw, receipt)
	}
	return receipt, err
}

func wpReadPublishedContract(ctx context.Context, client wordpress.Connector, identity wordpress.ReleaseIdentity,
	id int64, path string, media bool) (wordpress.ReleaseObject, error) {
	if media {
		return client.ReadMediaReleaseObject(ctx, identity, id, path)
	}
	return client.ReadReleaseObject(ctx, identity, id, path)
}
