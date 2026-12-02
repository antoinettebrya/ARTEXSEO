package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

type wpReleasePilot struct {
	Site               string    `json:"site_id"`
	Connection         string    `json:"connection_id"`
	ConnectionRevision int       `json:"connection_revision"`
	Remote             string    `json:"remote_site_identity"`
	Profile            string    `json:"profile_hash"`
	Capability         string    `json:"capability_version"`
	PilotEvidence      string    `json:"wrt30_evidence_sha256"`
	Expires            time.Time `json:"authorized_until"`
}

func currentWPReleasePilot() wpReleasePilot {
	var p wpReleasePilot
	if os.Getenv("ARTEX_SEO_WORDPRESS_RELEASE_PILOT") != "1" {
		return p
	}
	f, err := os.Open(os.Getenv("ARTEX_SEO_WORDPRESS_RELEASE_PILOT_FILE"))
	if err != nil {
		return p
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 8192))
	dec.DisallowUnknownFields()
	if dec.Decode(&p) != nil || dec.Decode(new(json.RawMessage)) != io.EOF || p.Site == "" ||
		!wordpress.ValidID(p.Connection) || p.ConnectionRevision < 1 || !wordpress.ValidID(p.Remote) ||
		!wordpress.ValidHash(p.Profile) || !wordpress.ValidHash(p.Capability) || !wordpress.ValidHash(p.PilotEvidence) ||
		!time.Now().Before(p.Expires) {
		return wpReleasePilot{}
	}
	return p
}

func (p wpReleasePilot) matches(c db.SEOBridgeConnection) bool {
	return p.Site != "" && p.Site == c.Site && p.Connection == c.ID && p.ConnectionRevision == c.Revision &&
		p.Remote == c.Remote && p.Profile == c.ProfileHash && c.Version2 && c.Status == "verified" &&
		time.Now().Before(p.Expires)
}

func (s *Server) releaseClient(ctx context.Context, c db.SEOBridgeConnection) (wordpress.Connector, wordpress.ReleaseIdentity, error) {
	client, err := s.wpConnector(c)
	if err != nil {
		return client, wordpress.ReleaseIdentity{}, err
	}
	if err := client.HealthCheck(ctx, c.Profile.Identity); err != nil {
		return client, wordpress.ReleaseIdentity{}, err
	}
	id, err := client.GetReleaseIdentity(ctx, c.Profile.Identity)
	return client, id, err
}

func wpRenderReleaseBlocks(blocks []wpDraftBlock) (string, error) {
	body, err := wpRenderBlocks(blocks)
	// WordPress runs registered shortcodes in rendered post content.
	body = strings.NewReplacer("[", "&#91;", "]", "&#93;").Replace(body)
	return body, err
}

func wpReleaseFields(article db.SEOArticleDraft, status, title string) (wordpress.ReleaseFields, error) {
	blocks := make([]wpDraftBlock, 0, len(article.Sections)*2+len(article.FAQ)*2+1)
	for _, section := range article.Sections {
		blocks = append(blocks, wpDraftBlock{Kind: "heading", Level: section.Level, Text: section.Heading})
		for _, p := range section.Paragraphs {
			blocks = append(blocks, wpDraftBlock{Kind: "paragraph", Text: p})
		}
	}
	if len(article.FAQ) > 0 {
		blocks = append(blocks, wpDraftBlock{Kind: "heading", Level: 2, Text: "FAQ"})
		for _, faq := range article.FAQ {
			blocks = append(blocks, wpDraftBlock{Kind: "heading", Level: 3, Text: faq.Question},
				wpDraftBlock{Kind: "paragraph", Text: faq.Answer})
		}
	}
	body, err := wpRenderReleaseBlocks(blocks)
	if err != nil || body == "" || len(body) > 120000 || title == "" || len(title) > 1024 ||
		strings.ContainsAny(title, "<>[]\r\n\x00") || strings.ContainsRune(body, '\x00') {
		return wordpress.ReleaseFields{}, wordpress.ErrUnsupported
	}
	return wordpress.ReleaseFields{Title: title, Content: body, Status: status}, nil
}

func wpReleaseOriginal(original *db.SEOOriginalContent, fields wordpress.ReleaseFields) bool {
	if original == nil || fields.Status != "publish" || original.Title != fields.Title {
		return false
	}
	blocks := make([]wpDraftBlock, 0, len(original.Blocks))
	for i, b := range original.Blocks {
		if i == 0 && b.Kind == "heading" && b.HeadingLevel == 1 && b.Text == fields.Title {
			continue // The public theme supplies the post's title heading.
		}
		if b.Kind != "paragraph" && (b.Kind != "heading" || b.HeadingLevel != 2 && b.HeadingLevel != 3) {
			return false
		}
		blocks = append(blocks, wpDraftBlock{Kind: b.Kind, Level: b.HeadingLevel, Text: b.Text})
	}
	body, err := wpRenderReleaseBlocks(blocks)
	return err == nil && body != "" && body == fields.Content
}

func (s *Server) prepareSEORelease(ctx context.Context, stage db.SEOClaimedWorkflowStage, token, action string,
	parent *db.SEOReleaseExecution) (*db.SEOReleaseExecution, bool, error) {
	tx, err := s.m.pg.BeginSEORelease(ctx, stage.SharedTaskID, stage.Intent, token)
	if err != nil {
		return nil, false, err
	}
	defer tx.Close()
	existing, err := tx.TaskRelease(action)
	if err != nil || existing != nil {
		return existing, false, err
	}
	pilot := currentWPReleasePilot()
	if pilot.Site != tx.Site.ID {
		return nil, false, errWPReleasePilot
	}
	c, err := tx.Connection("")
	if err != nil {
		return nil, false, err
	}
	if !pilot.matches(c) || c.Origin != tx.Site.Origin {
		return nil, false, errWPReleasePilot
	}
	a, article, err := tx.ReleaseAuthority(action)
	if err != nil {
		return nil, false, err
	}
	client, identity, err := s.releaseClient(ctx, c)
	if err != nil {
		return nil, false, err
	}
	if identity.Revision != pilot.Capability || !slices.Contains(identity.Actions, action) ||
		action == wordpress.StageDraft && !slices.Contains(identity.Actions, wordpress.PublishDraft) {
		return nil, false, db.ErrSEOReleaseAuthority
	}
	run := tx.Run()
	var before wordpress.ReleaseObject
	var fields wordpress.ReleaseFields
	var parentID string
	switch action {
	case wordpress.StageDraft:
		fields, err = wpReleaseFields(article.Draft, "draft", article.Draft.Title)
	case wordpress.PublishDraft:
		if parent == nil || parent.Summary.Status != "verified" || parent.Summary.Receipt == nil {
			return nil, false, db.ErrSEOReleaseAuthority
		}
		parentID = parent.Command.Grant.ID
		before, err = client.ReadReleaseObject(ctx, identity, parent.Summary.Receipt.ObjectID, run.TargetPath)
		if err == nil && (before.Fields.Status != "draft" || before.Version != parent.Summary.Receipt.Version ||
			before.Fields.Hash() != parent.Command.Grant.After || a.ID != parent.Command.Grant.Approval) {
			return nil, false, wordpress.ErrConflict
		}
		fields = before.Fields
		fields.Status = "publish"
	case wordpress.UpdateReleased:
		var mapping db.SEOBridgeObject
		mapping, err = tx.Object(c, run.TargetPath)
		if err != nil {
			return nil, false, err
		}
		if mapping.Kind != "post" || mapping.PageID != "" && mapping.PageID != run.PageID {
			return nil, false, wordpress.ErrConflict
		}
		before, err = client.ReadReleaseObject(ctx, identity, mapping.ID, run.TargetPath)
		if err == nil {
			if !wpReleaseOriginal(run.Original, before.Fields) {
				return nil, false, wordpress.ErrConflict
			}
			fields, err = wpReleaseFields(article.Draft, "publish", before.Fields.Title)
			if err == nil && fields.Content == before.Fields.Content {
				return nil, false, errWPReleaseUnchanged
			}
		}
	case wordpress.RestoreRelease:
		if parent == nil || parent.Summary.Status != "verified" || parent.Summary.Receipt == nil || parent.BeforeFields == nil ||
			parent.Command.Grant.Action != wordpress.UpdateReleased || parent.BeforeFields.Hash() != parent.Command.Grant.Before {
			return nil, false, db.ErrSEOReleaseAuthority
		}
		parentID = parent.Command.Grant.ID
		before, err = client.ReadReleaseObject(ctx, identity, parent.Summary.Receipt.ObjectID, run.TargetPath)
		if err == nil && (before.Fields.Status != "publish" || before.Version != parent.Summary.Receipt.Version ||
			before.Fields.Hash() != parent.Command.Grant.After || a.ID != parent.Command.Grant.Approval) {
			return nil, false, wordpress.ErrConflict
		}
		fields = *parent.BeforeFields
	default:
		return nil, false, wordpress.ErrUnsupported
	}
	if err != nil {
		return nil, false, err
	}
	op, err := tx.ReserveRelease(c, identity, a, action, before, fields, parentID)
	if err != nil {
		return nil, false, err
	}
	return op, true, tx.Commit()
}

var (
	errWPReleasePilot     = errors.New("wrt30_blocked")
	errWPReleaseUnchanged = errors.New("wordpress_content_unchanged")
)

func (s *Server) sendSEORelease(ctx context.Context, stage db.SEOClaimedWorkflowStage, token string,
	op *db.SEOReleaseExecution) error {
	// Retain the local authority lock through the signed window if delivery is
	// uncertain. Cancellation still interrupts all remote requests.
	lockCtx, release := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer release()
	tx, err := s.m.pg.BeginSEORelease(lockCtx, stage.SharedTaskID, stage.Intent, token)
	if err != nil {
		return err
	}
	defer tx.Close()
	current, err := tx.ReleaseOperation(op.Command.Grant.ID)
	if err != nil {
		return err
	}
	if current == nil {
		return db.ErrSEOReleaseAuthority
	}
	c, err := tx.AuthorizeReleaseDispatch(current)
	if err != nil && !wpReleaseAuthorityError(err) {
		return err
	}
	pilot := currentWPReleasePilot()
	if err != nil || !pilot.matches(c) || pilot.Capability != current.Command.Grant.Capability {
		return denySEORelease(tx.SEOBridgeTx, current, "authority_changed")
	}
	client, identity, err := s.releaseClient(ctx, c)
	if err != nil || identity.Revision != pilot.Capability || !slices.Contains(identity.Actions, current.Command.Grant.Action) {
		return denySEORelease(tx.SEOBridgeTx, current, "connection_changed")
	}
	now, err := tx.Clock()
	if err != nil {
		return err
	}
	lockDeadline, _ := lockCtx.Deadline()
	reservationDayEnd := current.Command.Grant.Issued.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	deadline := minTime(now.Add(7*time.Second), current.Command.Grant.Expires, pilot.Expires,
		lockDeadline.Add(-2*time.Second), reservationDayEnd)
	if bound, ok := ctx.Deadline(); ok {
		deadline = minTime(deadline, bound)
	}
	if !deadline.After(now.Add(time.Second)) {
		return denySEORelease(tx.SEOBridgeTx, current, "grant_expired")
	}
	callCtx, cancel := context.WithDeadline(ctx, deadline)
	// The dispatch reservation is already durable. Only this claim receives
	// the send opportunity. Every other path reads the original operation ID.
	sendErr := client.SendRelease(callCtx, current.Command, current.Payload, token, now, deadline)
	cancel()
	if sendErr != nil {
		timer := time.NewTimer(time.Until(deadline.Add(2 * time.Second)))
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-lockCtx.Done():
			return lockCtx.Err()
		}
	}
	return tx.Commit()
}

func denySEORelease(tx *db.SEOBridgeTx, op *db.SEOReleaseExecution, reason string) error {
	if err := tx.RecordRelease(op, "denied", reason, nil, nil); err != nil {
		return err
	}
	return tx.Commit()
}

func wpReleaseAuthorityError(err error) bool {
	return errors.Is(err, db.ErrSEOReleaseAuthority) || errors.Is(err, db.ErrSEOAutonomousConflict) ||
		errors.Is(err, db.ErrSEOAutonomousPolicy) || errors.Is(err, db.ErrSEOAutonomousQuota) ||
		errors.Is(err, db.ErrSEOModelIndependence) || errors.Is(err, db.ErrSEOModelUnavailable) ||
		errors.Is(err, db.ErrSEOTaskNotFound)
}

func (s *Server) observeSEORelease(ctx context.Context, tx *db.SEOBridgeTx, op *db.SEOReleaseExecution) (*db.SEOReleaseExecution, error) {
	if op.Summary.Status == "verified" || op.Summary.Status == "denied" || op.Summary.Status == "conflict" {
		return op, nil
	}
	g := op.Command.Grant
	c, err := tx.Connection(g.Connection)
	if err == nil && c.Remote == g.Remote && c.Origin == tx.Site.Origin {
		return s.readSEORelease(ctx, tx, c, op)
	}
	if err != nil && !errors.Is(err, db.ErrSEOTaskNotFound) {
		return nil, err
	}
	return storeSEOReleaseObservation(tx, op, "delivery_unknown", "connection_changed", nil, nil)
}

func (s *Server) readSEORelease(ctx context.Context, tx *db.SEOBridgeTx, c db.SEOBridgeConnection,
	op *db.SEOReleaseExecution) (*db.SEOReleaseExecution, error) {
	client, id, err := s.releaseClient(ctx, c)
	if err != nil {
		return storeSEOReleaseObservation(tx, op, "delivery_unknown", "connection_unavailable", nil, nil)
	}
	receipt, err := client.LookupRelease(ctx, op.Command.Grant.ID)
	if err != nil {
		return storeSEOReleaseObservation(tx, op, "delivery_unknown", "receipt_unavailable", nil, nil)
	}
	if !receipt.Matches(op.Command, op.Payload) {
		return storeSEOReleaseObservation(tx, op, "delivery_unknown", "receipt_mismatch", nil, nil)
	}
	object, err := client.ReadReleaseObject(ctx, id, receipt.ObjectID, op.Command.Path)
	if err != nil {
		return storeSEOReleaseObservation(tx, op, "readback_pending", "readback_unavailable", &receipt, nil)
	}
	evidence := &db.SEOReleaseObservation{URL: object.URL, Version: object.Version, Hash: object.Fields.Hash(),
		Status: object.Fields.Status, Modified: object.Modified, At: time.Now().UTC()}
	if object.Version != receipt.Version || object.RevisionID != receipt.RevisionID || evidence.Hash != receipt.After ||
		object.RevisionID > 0 && object.RevisionFields != receipt.After {
		return storeSEOReleaseObservation(tx, op, "conflict", "independent_readback_changed", &receipt, evidence)
	}
	if op.Command.Grant.Action != wordpress.StageDraft {
		if err := tx.RememberReleaseObject(c, op.Command.Path, object); err != nil {
			return nil, err
		}
	}
	verified, err := storeSEOReleaseObservation(tx, op, "verified", "", &receipt, evidence)
	if err != nil {
		return nil, err
	}
	return verified, tx.ScheduleReleaseMonitoring(verified)
}

func storeSEOReleaseObservation(tx *db.SEOBridgeTx, op *db.SEOReleaseExecution, status, reason string,
	receipt *wordpress.ReleaseReceipt, evidence *db.SEOReleaseObservation) (*db.SEOReleaseExecution, error) {
	if err := tx.RecordRelease(op, status, reason, receipt, evidence); err != nil {
		return nil, err
	}
	return tx.ReleaseOperation(op.Command.Grant.ID)
}

func (s *Server) executeSEORelease(ctx context.Context, stage db.SEOClaimedWorkflowStage, token, action string,
	parent *db.SEOReleaseExecution) (*db.SEOReleaseExecution, error) {
	op, fresh, err := s.prepareSEORelease(ctx, stage, token, action, parent)
	if err != nil {
		return nil, err
	}
	if fresh {
		if err := s.sendSEORelease(ctx, stage, token, op); err != nil {
			return nil, err
		}
	}
	tx, err := s.m.pg.BeginSEORelease(ctx, stage.SharedTaskID, stage.Intent, token)
	if err != nil {
		return nil, err
	}
	defer tx.Close()
	op, err = tx.ReleaseOperation(op.Command.Grant.ID)
	if err == nil && op != nil {
		op, err = s.observeSEORelease(ctx, tx.SEOBridgeTx, op)
	}
	if err != nil {
		return nil, err
	}
	return op, tx.Commit()
}

func (s *Server) runSEOHostStage(ctx context.Context, stage db.SEOClaimedWorkflowStage, token string) (db.SEOWorkflowOutput, error) {
	if stage.Type == db.SEOMonitorStage {
		return s.runSEOReleaseMonitor(ctx, stage, token)
	}
	var op *db.SEOReleaseExecution
	var err error
	if stage.Type == db.SEOReleaseStage && stage.Content != nil && stage.Content.ReleasePolicy != nil {
		if stage.Content.Mode == "create" {
			op, err = s.executeSEORelease(ctx, stage, token, wordpress.StageDraft, nil)
			if err == nil && op != nil && op.Summary.Status == "verified" {
				op, err = s.executeSEORelease(ctx, stage, token, wordpress.PublishDraft, op)
			}
		} else {
			op, err = s.executeSEORelease(ctx, stage, token, wordpress.UpdateReleased, nil)
			if err == nil && op != nil && op.Summary.Status == "verified" && stage.Content.ReleasePolicy.Rollback {
				var rollback bool
				rollback, err = s.checkSEOReleaseRollback(ctx, stage, token, op)
				if err == nil && rollback {
					var restored *db.SEOReleaseExecution
					restored, err = s.executeSEORelease(ctx, stage, token, wordpress.RestoreRelease, op)
					if restored != nil {
						op = restored
					}
				}
			}
		}
	} else {
		return db.SEOWorkflowOutput{Error: "host_stage_unavailable"}, nil
	}

	status := db.SEOReleaseSummary{Status: "blocked", Task: stage.TaskID, Path: stage.Content.TargetPath}
	if err == nil && op != nil {
		status = op.Summary
	} else {
		switch {
		case errors.Is(err, errWPReleasePilot):
			status.Reason = "wrt30_blocked"
		case errors.Is(err, db.ErrSEOAutonomousQuota):
			status.Reason = "daily_quota"
		case wpReleaseAuthorityError(err):
			status.Reason = "authority_changed"
		case errors.Is(err, wordpress.ErrConflict) || errors.Is(err, wordpress.ErrUnsupported) ||
			errors.Is(err, wordpress.ErrAbsent) || errors.Is(err, wordpress.ErrAuth) || errors.Is(err, wordpress.ErrIdentity) ||
			errors.Is(err, wordpress.ErrInvalid) || errors.Is(err, wordpress.ErrRedirect):
			status.Reason = "target_or_capability_changed"
		case errors.Is(err, errWPReleaseUnchanged):
			status.Status, status.Reason = "unchanged", "already_current"
		case errors.Is(err, wordpress.ErrRemote):
			status.Reason = "connection_unavailable"
		case err != nil:
			return db.SEOWorkflowOutput{}, err
		default:
			return db.SEOWorkflowOutput{}, db.ErrSEOBridgeState
		}
	}
	raw, err := json.Marshal(status)
	var problem string
	if status.Status == "delivery_unknown" || status.Status == "readback_pending" {
		problem = "wordpress_delivery_unknown"
	}
	if status.Status == "conflict" {
		problem = "wordpress_readback_conflict"
	}
	return db.SEOWorkflowOutput{Result: raw, Error: problem}, err
}
