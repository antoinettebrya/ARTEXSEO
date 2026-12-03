package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Autumn-27/artex/internal/wordpress"
)

func (x *SEOReleaseTx) MediaAsset(approved SEOApprovedImage) (SEOImageAsset, error) {
	asset, err := ReadSEOImageAsset(x.ctx, x.q, x.run.SiteID, x.run.TaskID, approved.AssetID)
	if err != nil {
		return asset, err
	}
	if asset.PlanID != approved.Plan.ID || asset.SHA256 != approved.SHA256 || asset.SHA256 != wordpress.Hash(asset.Data) ||
		asset.Format != "webp" || asset.Size != approved.Size || len(asset.Data) != approved.Size ||
		asset.Width != approved.Width || asset.Height != approved.Height {
		return asset, ErrSEOAutonomousConflict
	}
	return asset, nil
}

func (x *SEOReleaseTx) checkMediaRelease(c SEOBridgeConnection, identity wordpress.ReleaseIdentity,
	a *SEOAutonomousApproval, before wordpress.ReleaseObject, after wordpress.ReleaseFields,
	body *wordpress.ReleaseBody, media *wordpress.ReleaseMedia) error {
	if a.ImageManifest == nil || a.ImageManifest.Admission != x.run.TopicAdmission ||
		a.ImageManifestHash != media.Manifest || identity.Media != wordpress.MediaContract ||
		body == nil || body.Contract != wordpress.MediaBodyContract || body.Source != wordpress.Hash([]byte(before.Fields.Content)) ||
		after.FeaturedMedia == nil || before.ID > 0 && before.Fields.FeaturedMedia == nil {
		return ErrSEOReleaseAuthority
	}
	rows, err := readSEOImportedMediaIDs(x.ctx, x.q, c, a.TaskID, a.ID, x.run.TopicAdmission)
	if err != nil {
		return err
	}
	if len(rows) != len(a.ImageManifest.Images) || !slices.Equal(rows, media.Operations) || media.Operations == nil {
		return ErrSEOReleaseAuthority
	}
	return nil
}

func (x *SEOReleaseTx) ImportedMedia(cmd wordpress.MediaCommand, raw []byte) (*wordpress.MediaReceipt, error) {
	if !x.mediaTarget(cmd) {
		return nil, ErrSEOAutonomousConflict
	}
	var saved []byte
	err := x.q.QueryRowContext(x.ctx, `SELECT record FROM seo.image_media_receipts
WHERE (site_id,task_id,approval_id,asset_id,operation_id,connection_id,connection_revision)=($1,$2,$3,$4,$5,$6,$7)`,
		cmd.Site, cmd.Task, cmd.Approval, cmd.Asset, cmd.ID, cmd.Connection, cmd.ConnectionRevision).Scan(&saved)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var receipt wordpress.MediaReceipt
	if err := json.Unmarshal(saved, &receipt); err != nil {
		return nil, err
	}
	if !receipt.Matches(cmd, raw) {
		return nil, ErrSEOAutonomousConflict
	}
	return &receipt, nil
}

func (x *SEOReleaseTx) RememberImportedMedia(cmd wordpress.MediaCommand, raw []byte, receipt wordpress.MediaReceipt) error {
	if !x.mediaTarget(cmd) || !receipt.Matches(cmd, raw) {
		return ErrSEOAutonomousConflict
	}
	record, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.image_media_receipts(site_id,task_id,approval_id,asset_id,operation_id,connection_id,connection_revision,record)
VALUES($1,$2,$3,$4,$5,$6,$7,$8)
ON CONFLICT (site_id,task_id,asset_id) DO NOTHING`,
		cmd.Site, cmd.Task, cmd.Approval, cmd.Asset, cmd.ID, cmd.Connection, cmd.ConnectionRevision, record)
	if err != nil {
		return err
	}
	bound, err := x.ImportedMedia(cmd, raw)
	if err != nil {
		return err
	}
	if bound == nil || bound.AttachmentID != receipt.AttachmentID || bound.URL != receipt.URL {
		return ErrSEOAutonomousConflict
	}
	return nil
}

func (x *SEOReleaseTx) mediaTarget(cmd wordpress.MediaCommand) bool {
	return cmd.Site == x.run.SiteID && cmd.Task == x.run.TaskID && cmd.Path == x.run.TargetPath && cmd.Admission == x.run.TopicAdmission
}

func (x *SEOBridgeTx) ProposalImagePreview(proposal, asset string) (SEOImageAsset, error) {
	run, err := readSEOContentRun(x.ctx, x.q, x.Site.ID, proposal)
	if err != nil {
		return SEOImageAsset{}, err
	}
	return ReadSEOImageAsset(x.ctx, x.q, run.SiteID, run.TaskID, asset)
}

func readSEOImportedMediaIDs(ctx context.Context, q *sql.Tx, c SEOBridgeConnection, task, approval, admission string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT operation_id FROM seo.image_media_receipts
WHERE (site_id,task_id,approval_id,connection_id,connection_revision)=($1,$2,$3,$4,$5)
  AND COALESCE(record->>'topic_admission_id','')=$6 ORDER BY operation_id`,
		c.Site, task, approval, c.ID, c.Revision, admission)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (x *SEOBridgeTx) ReleaseMediaReceipts(op *SEOReleaseExecution) ([]wordpress.MediaReceipt, error) {
	media := op.Command.Media
	if media == nil || len(media.Operations) == 0 {
		return nil, nil
	}
	g := op.Command.Grant
	rows, err := x.q.QueryContext(x.ctx, `SELECT record FROM seo.image_media_receipts
WHERE (site_id,task_id,approval_id,connection_id,connection_revision)=($1,$2,$3,$4,$5) AND operation_id=ANY($6::uuid[])`,
		x.Site.ID, g.Task, g.Approval, g.Connection, g.ConnectionRevision, media.Operations)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []wordpress.MediaReceipt
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var receipt wordpress.MediaReceipt
		if err := json.Unmarshal(raw, &receipt); err != nil {
			return nil, err
		}
		if receipt.Manifest != media.Manifest || receipt.Path != op.Command.Path || receipt.Remote != g.Remote || receipt.Admission != g.Admission {
			return nil, ErrSEOAutonomousConflict
		}
		result = append(result, receipt)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(result) != len(media.Operations) {
		return nil, ErrSEOAutonomousConflict
	}
	return result, nil
}

type SEOImageProgress struct {
	PlanID       string `json:"plan_id"`
	Kind         string `json:"kind"`
	Generation   int    `json:"generation"`
	Attempt      int    `json:"attempt"`
	Status       string `json:"status"`
	AssetID      string `json:"asset_id,omitempty"`
	Alt          string `json:"alt,omitempty"`
	Reserved     bool   `json:"reserved"`
	PriceKnown   bool   `json:"price_known"`
	CostMicros   int64  `json:"cost_micros"`
	AttachmentID int64  `json:"attachment_id,omitempty"`
}

func (x *SEOBridgeTx) proposalImageProgress(run *SEOContentRun) ([]SEOImageProgress, error) {
	rows, err := x.q.QueryContext(x.ctx, `SELECT a.plan_id,a.kind,a.generation,a.attempt,
COALESCE(r.status,'pending'),COALESCE(a.asset_id::text,r.detail->>'asset_id',''),
COALESCE(r.detail->>'alt',''),COALESCE(r.status='unknown',true),a.reserved_micros>0,
COALESCE(r.charged_micros,a.reserved_micros),COALESCE((m.record->>'attachment_id')::bigint,0)
FROM seo.image_attempts a LEFT JOIN seo.image_attempt_results r ON r.attempt_id=a.id
LEFT JOIN seo.image_media_receipts m ON (m.site_id,m.task_id,m.asset_id)=(a.site_id,a.task_id,a.asset_id)
WHERE (a.site_id,a.task_id)=($1,$2) ORDER BY a.started_at,a.id`, run.SiteID, run.TaskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []SEOImageProgress
	for rows.Next() {
		var item SEOImageProgress
		if err := rows.Scan(&item.PlanID, &item.Kind, &item.Generation, &item.Attempt, &item.Status,
			&item.AssetID, &item.Alt, &item.Reserved, &item.PriceKnown, &item.CostMicros, &item.AttachmentID); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}
