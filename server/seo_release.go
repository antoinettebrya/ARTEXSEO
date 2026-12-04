package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/seoimage"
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

func wpReleaseDraftBlocks(article db.SEOArticleDraft) []wpDraftBlock {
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
	return blocks
}

func wpReleaseFields(article db.SEOArticleDraft, status, title string) (wordpress.ReleaseFields, error) {
	body, err := wpRenderReleaseBlocks(wpReleaseDraftBlocks(article))
	if err != nil || body == "" || len(body) > 120000 || title == "" || len(title) > 1024 ||
		strings.ContainsAny(title, "<>[]\r\n\x00") || strings.ContainsRune(body, '\x00') {
		return wordpress.ReleaseFields{}, wordpress.ErrUnsupported
	}
	return wordpress.ReleaseFields{Title: title, Content: body, Status: status}, nil
}

func wpReleaseOriginal(original *db.SEOOriginalContent, fields wordpress.ReleaseFields) bool {
	if original == nil || original.KeepsWordPressSlots() || fields.Status != "publish" || original.Title != fields.Title ||
		original.WordPressBodyHash != "" && original.WordPressBodyHash != wordpress.Hash([]byte(fields.Content)) {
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
	run := tx.Run()
	if action == wordpress.UpdateReleased {
		if recaptured, err := tx.SourceRecaptured(); err != nil {
			return nil, false, err
		} else if recaptured {
			return nil, false, errWPSourceRecaptured
		}
	}
	existing, err := tx.TaskRelease(action)
	if err != nil {
		return nil, false, err
	}
	// An R6-02 reservation could have bound a live hash that was absent
	// from the approved source. An unsent one may be retired by recapture.
	if existing != nil && !(action == wordpress.UpdateReleased && existing.Command.Body != nil &&
		existing.Summary.Status == "reserved" && existing.Summary.SentAt == nil && existing.Summary.Grant.Revoked == nil &&
		run.Original != nil && run.Original.WordPressBodyHash == "") {
		return existing, false, nil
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
	if errors.Is(err, db.ErrSEOPageUpdateStale) {
		return nil, false, refreshManagedReleaseSource(tx, "managed_evidence_changed")
	}
	if err != nil {
		return nil, false, err
	}
	client, identity, err := s.releaseClient(ctx, c)
	if err != nil {
		return nil, false, err
	}
	adapter, adapterRevision := run.SEOFieldsCapability()
	if adapter != "" && !identity.SupportsSEO(adapter, adapterRevision) {
		return nil, false, errWPSEOAdapter
	}
	if identity.Revision != pilot.Capability || !tx.ReleaseCapability(action, identity) {
		return nil, false, db.ErrSEOReleaseAuthority
	}
	mediaRelease := a.ImageManifest != nil
	managedRelease := run.PageUpdate != nil
	if mediaRelease && (identity.Media != wordpress.MediaContract || article.Draft.Body == nil) {
		return nil, false, wordpress.ErrUnsupported
	}
	if managedRelease && (mediaRelease || identity.ManagedUpdate != wordpress.ManagedPublishContract) {
		return nil, false, wordpress.ErrUnsupported
	}
	if !managedRelease && strings.Count(strings.Trim(run.TargetPath, "/"), "/") > 0 && identity.Body != wordpress.BodyContract {
		return nil, false, wordpress.ErrUnsupported
	}
	var before wordpress.ReleaseObject
	var fields wordpress.ReleaseFields
	var body *wordpress.ReleaseBody
	var media *wordpress.ReleaseMedia
	var parentID string
	var originalHead *wordpress.SEOHead
	readPost := func(objectID int64) (wordpress.ReleaseObject, error) {
		if adapter != "" {
			return client.ReadSEOReleaseObject(ctx, identity, objectID, run.TargetPath, mediaRelease)
		}
		return wpReadPublishedContract(ctx, client, identity, objectID, run.TargetPath, mediaRelease)
	}
	switch action {
	case wordpress.StageDraft:
		if run.TopicAdmission != "" {
			occupied, err := client.CreateTargetOccupied(ctx, identity, run.TargetPath)
			if err != nil {
				return nil, false, err
			}
			if occupied {
				return nil, false, wordpress.ErrConflict
			}
		}
		if mediaRelease {
			fields = wordpress.ReleaseFields{Status: "draft", Title: article.Draft.Title}
		} else {
			fields, err = wpReleaseFields(article.Draft, "draft", article.Draft.Title)
		}
	case wordpress.PublishDraft:
		if parent == nil || parent.Summary.Status != "verified" || parent.Summary.Receipt == nil || parent.Summary.Grant.Revoked != nil ||
			parent.Command.Path != run.TargetPath || parent.Command.Grant.Site != run.SiteID || parent.Command.Grant.Task != run.TaskID ||
			parent.Command.Grant.Admission != run.TopicAdmission {
			return nil, false, db.ErrSEOReleaseAuthority
		}
		parentID = parent.Command.Grant.ID
		before, err = readPost(parent.Summary.Receipt.ObjectID)
		if err == nil && (before.Fields.Status != "draft" || before.Version != parent.Summary.Receipt.Version ||
			before.Fields.Hash() != parent.Command.Grant.After || a.ID != parent.Command.Grant.Approval) {
			return nil, false, wordpress.ErrConflict
		}
		fields = before.Fields
		fields.Status = "publish"
	case wordpress.UpdateReleased:
		if update := run.PageUpdate; update != nil {
			if adapter != "" {
				before, err = client.ReadSEOManagedReleaseObject(ctx, identity, update.Kind, update.ObjectID, run.TargetPath)
			} else {
				before, err = client.ReadManagedReleaseObject(ctx, identity, update.Kind, update.ObjectID, run.TargetPath)
			}
			if err != nil {
				if errors.Is(err, wordpress.ErrAbsent) || errors.Is(err, wordpress.ErrConflict) {
					return nil, false, refreshManagedReleaseSource(tx, "managed_object_changed")
				}
				return nil, false, err
			}
			if before.ID != update.ObjectID || before.Version != update.Version || before.Author != update.AuthorID || before.URL != run.TargetURL ||
				adapter != "" && (run.Original == nil || run.Original.WordPressSEOHash == "" ||
					before.Fields.SEOSourceHash() != run.Original.WordPressSEOHash) {
				return nil, false, refreshManagedReleaseSource(tx, "managed_object_changed")
			}
			fields, err = wpManagedReleaseFields(ctx, run, before, article.Draft, client)
			if errors.Is(err, wordpress.ErrConflict) {
				return nil, false, refreshManagedReleaseSource(tx, "managed_object_changed")
			}
			if err == nil && run.Original.ManagedBody.Repair {
				err = validatePageOptimization(update, before.Fields.Content, fields.Content)
			}
			if errors.Is(err, errWPReleaseUnchanged) || errors.Is(err, errWPManagedIssuesUnresolved) {
				outcome := update.OptimizationOutcome(before.Fields.Content, false)
				if markErr := tx.MarkManagedPageUnchanged(outcome); markErr != nil {
					return nil, false, markErr
				}
				if commitErr := tx.Commit(); commitErr != nil {
					return nil, false, commitErr
				}
				if len(outcome.Remaining) != 0 {
					return nil, false, errWPManagedIssuesUnresolved
				}
				return nil, false, errWPReleaseUnchanged
			}
			body = &wordpress.ReleaseBody{Contract: wordpress.ManagedBodyContract, Source: run.Original.WordPressBodyHash}
			if run.Original.ManagedBody.Repair {
				body.Contract = wordpress.ManagedBodyRepairContract
			}
			break
		}
		var mapping db.SEOBridgeObject
		mapping, err = tx.Object(c, run.TargetPath)
		if err != nil {
			return nil, false, err
		}
		if mapping.Kind != "post" || mapping.PageID != "" && mapping.PageID != run.PageID {
			return nil, false, wordpress.ErrConflict
		}
		before, err = readPost(mapping.ID)
		if err == nil && adapter != "" {
			switch {
			case run.Original == nil:
				return nil, false, wordpress.ErrConflict
			case run.Original.WordPressSEOHash == "":
				return nil, false, recaptureWPReleaseSource(ctx, tx, a, c, before, client, existing)
			case run.Original.WordPressSEOHash != before.Fields.SEOSourceHash():
				return nil, false, wordpress.ErrConflict
			}
		}
		if err == nil && mediaRelease {
			if run.Original == nil || run.Original.Title != before.Fields.Title || before.Fields.Status != "publish" {
				return nil, false, wordpress.ErrConflict
			}
			if !wpReleaseOriginal(run.Original, before.Fields) {
				if run.Original.WordPressBodyHash == "" {
					return nil, false, recaptureWPReleaseSource(ctx, tx, a, c, before, client, existing)
				}
				if !run.Original.KeepsWordPressSlots() ||
					run.Original.WordPressBodyHash != wordpress.Hash([]byte(before.Fields.Content)) {
					return nil, false, wordpress.ErrConflict
				}
				// Verify protected ranges and frozen editable slots before
				// authorizing any media upload.
				if _, err := wpStructuredReleaseFields(ctx, run, before, article.Draft, client); err != nil {
					return nil, false, err
				}
			}
			fields = before.Fields
		} else if err == nil {
			if existing == nil && wpReleaseOriginal(run.Original, before.Fields) {
				fields, err = wpReleaseFields(article.Draft, "publish", before.Fields.Title)
			} else {
				if identity.Body != wordpress.BodyContract {
					return nil, false, wordpress.ErrUnsupported
				}
				if run.Original != nil && run.Original.WordPressBodyHash == "" {
					return nil, false, recaptureWPReleaseSource(ctx, tx, a, c, before, client, existing)
				}
				fields, err = wpStructuredReleaseFields(ctx, run, before, article.Draft, client)
				body = &wordpress.ReleaseBody{Contract: wordpress.BodyContract, Source: wordpress.Hash([]byte(before.Fields.Content))}
			}
			if err == nil && fields.Content == before.Fields.Content && before.Fields.Equal(article.Draft.ApplySEOMetadata(before.Fields)) {
				return nil, false, errWPReleaseUnchanged
			}
		}
	case wordpress.RestoreRelease:
		if parent == nil || parent.Summary.Observed == nil || parent.Summary.Receipt == nil || parent.BeforeFields == nil ||
			parent.Summary.Grant.Revoked != nil ||
			parent.Command.Grant.Action != wordpress.UpdateReleased || parent.BeforeFields.Hash() != parent.Command.Grant.Before {
			return nil, false, db.ErrSEOReleaseAuthority
		}
		parentID = parent.Command.Grant.ID
		before, err = wpReadReleaseCommandObject(ctx, client, identity, parent.Summary.Receipt.ObjectID, parent.Command)
		if err == nil && (before.Fields.Status != "publish" || before.Version != parent.Summary.Receipt.Version ||
			before.Fields.Hash() != parent.Command.Grant.After || a.ID != parent.Command.Grant.Approval) {
			return nil, false, wordpress.ErrConflict
		}
		fields = *parent.BeforeFields
		originalHead = parent.Command.SEOOriginalHead
		if managedRelease {
			if parent.Command.Grant.PageAdmission != run.PageUpdate.ID || before.Author != run.PageUpdate.AuthorID {
				return nil, false, wordpress.ErrConflict
			}
			body = &wordpress.ReleaseBody{Contract: parent.Command.Body.Contract, Source: wordpress.Hash([]byte(before.Fields.Content))}
		} else if parent.Command.Body != nil && !mediaRelease {
			if identity.Body != wordpress.BodyContract {
				return nil, false, wordpress.ErrUnsupported
			}
			body = &wordpress.ReleaseBody{Contract: wordpress.BodyContract, Source: wordpress.Hash([]byte(before.Fields.Content))}
		}
	default:
		return nil, false, wordpress.ErrUnsupported
	}
	if err != nil {
		return nil, false, err
	}
	if adapter != "" && action != wordpress.RestoreRelease {
		fields = article.Draft.ApplySEOMetadata(fields)
		if action == wordpress.UpdateReleased {
			page, err := client.ProbeReleasedPage(ctx, run.TargetPath, false)
			if err != nil || page.Status >= 500 || page.Status == 429 {
				return nil, false, wordpress.ErrRemote
			}
			head := page.ObserveSEOHead()
			if page.Status != 200 || page.URL != run.TargetURL || !head.Valid() {
				return nil, false, errWPSEOHead
			}
			originalHead = &head
		}
	}
	if mediaRelease {
		body = &wordpress.ReleaseBody{Contract: wordpress.MediaBodyContract, Source: wordpress.Hash([]byte(before.Fields.Content))}
		if action == wordpress.RestoreRelease {
			media = parent.Command.Media
		} else {
			if err := tx.CheckReleaseReservation(action, parentID); err != nil {
				return nil, false, err
			}
			attachments, pendingMedia, err := s.importSEOReleaseMedia(ctx, tx, c, client, identity, a, token, pilot)
			if err != nil {
				return nil, false, err
			}
			media = pendingMedia
			if action == wordpress.StageDraft || action == wordpress.UpdateReleased {
				plan := make([]seoimage.PlanItem, 0, len(a.ImageManifest.Images))
				for _, image := range a.ImageManifest.Images {
					plan = append(plan, image.Plan)
				}
				var featured int64
				if action == wordpress.UpdateReleased && run.Original.KeepsWordPressSlots() {
					fields.Content, featured, err = wpCompileFixedImageBody(run.Original, before.Fields, *article.Draft.Body,
						plan, attachments, c.Origin, stage.Scope.Paths)
				} else {
					fields.Content, featured, err = wpCompileImageBody(*article.Draft.Body, plan,
						attachments, c.Origin, stage.Scope.Paths)
				}
				if err != nil {
					return nil, false, err
				}
				if featured == 0 && before.Fields.FeaturedMedia != nil {
					featured = *before.Fields.FeaturedMedia
				}
				fields.FeaturedMedia = &featured
				if action == wordpress.UpdateReleased && fields.Equal(before.Fields) {
					return nil, false, errWPReleaseUnchanged
				}
			}
		}
	}
	op, err := tx.ReserveRelease(c, identity, a, action, before, fields, parentID, body, media, article, originalHead)
	if errors.Is(err, db.ErrSEOPageUpdateStale) {
		return nil, false, refreshManagedReleaseSource(tx, "managed_evidence_changed")
	}
	if err != nil {
		return nil, false, err
	}
	return op, true, tx.Commit()
}

var (
	errWPSEOAdapter              = errors.New("seo_metadata_adapter_unavailable")
	errWPSEOHead                 = errors.New("seo_metadata_original_head_unverified")
	errWPReleasePilot            = errors.New("wrt30_blocked")
	errWPReleaseUnchanged        = errors.New("wordpress_content_unchanged")
	errWPManagedIssuesUnresolved = errors.New("page_issues_unresolved")
	errWPSourceRecaptured        = errors.New("source_recaptured")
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
	if current.Summary.Status != "reserved" {
		return nil
	}
	c, err := tx.AuthorizeReleaseDispatch(current)
	if errors.Is(err, db.ErrSEOPageUpdateStale) {
		if err := tx.QueueManagedPageRecheck("managed_evidence_changed"); err != nil {
			return err
		}
		return denySEORelease(tx.SEOBridgeTx, current, "page_update_needs_new_evidence")
	}
	if err != nil && !wpReleaseAuthorityError(err) {
		return err
	}
	pilot := currentWPReleasePilot()
	if err != nil || !pilot.matches(c) || pilot.Capability != current.Command.Grant.Capability {
		return denySEORelease(tx.SEOBridgeTx, current, "authority_changed")
	}
	client, identity, err := s.releaseClient(ctx, c)
	if wpReleaseTemporary(err) {
		return err
	}
	if err != nil || identity.Revision != pilot.Capability || !tx.ReleaseCapability(current.Command.Grant.Action, identity) {
		return denySEORelease(tx.SEOBridgeTx, current, "connection_changed")
	}
	if g := current.Command.Grant; g.ObjectID > 0 {
		object, err := wpReadReleaseCommandObject(ctx, client, identity, g.ObjectID, current.Command)
		if wpReleaseTemporary(err) {
			return err
		}
		managed := tx.Run().PageUpdate
		if err != nil || object.Version != g.ObjectVersion || object.Fields.Hash() != g.Before ||
			managed != nil && object.Author != managed.AuthorID {
			if err := tx.RecordRelease(current, "conflict", "target_or_capability_changed", nil, nil); err != nil {
				return err
			}
			return tx.Commit()
		}
		if managed != nil && g.Action == wordpress.UpdateReleased && current.Command.Body.Contract == wordpress.ManagedBodyRepairContract {
			err := verifyManagedLinkTargets(ctx, tx, client, object.Fields.Content, current.Command.Fields.Content)
			if errors.Is(err, db.ErrSEOPageUpdateStale) || errors.Is(err, wordpress.ErrUnsupported) {
				if err := tx.QueueManagedPageRecheck("managed_link_target_changed"); err != nil {
					return err
				}
				return denySEORelease(tx.SEOBridgeTx, current, "managed_link_target_changed")
			}
			if err != nil {
				return err
			}
		}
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
		if err := tx.RecordRelease(current, "not_executed", "grant_expired", nil, nil); err != nil {
			return err
		}
		return tx.Commit()
	}
	callCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if err := callCtx.Err(); err != nil {
		return err
	}
	marked, err := s.m.pg.MarkSEOReleaseSend(callCtx, current, token, now, deadline)
	if err != nil || !marked {
		return err
	}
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
		errors.Is(err, db.ErrSEOTopicScope) ||
		errors.Is(err, db.ErrSEOModelIndependence) || errors.Is(err, db.ErrSEOModelUnavailable) ||
		errors.Is(err, db.ErrSEOTaskNotFound)
}

func wpReleaseTemporary(err error) bool {
	return errors.Is(err, wordpress.ErrRemote) || errors.Is(err, context.DeadlineExceeded)
}

func (s *Server) observeSEORelease(ctx context.Context, tx *db.SEOBridgeTx, op *db.SEOReleaseExecution) (*db.SEOReleaseExecution, error) {
	switch op.Summary.Status {
	case "verified", "restored", "denied", "conflict", "reserved", "not_executed", "revoked":
		return op, nil
	}
	g := op.Command.Grant
	c, err := tx.Connection(g.Connection)
	if err == nil && c.Remote == g.Remote && c.Origin == tx.Site.Origin && c.Status == "verified" {
		return s.readSEORelease(ctx, tx, c, op)
	}
	if err != nil && !errors.Is(err, db.ErrSEOTaskNotFound) {
		return nil, err
	}
	return pendingSEOReleaseObservation(tx, op, "connection_changed")
}

func (s *Server) readSEORelease(ctx context.Context, tx *db.SEOBridgeTx, c db.SEOBridgeConnection,
	op *db.SEOReleaseExecution) (*db.SEOReleaseExecution, error) {
	client, id, err := s.releaseClient(ctx, c)
	if err != nil {
		reason := "connection_changed"
		if wpReleaseTemporary(err) {
			reason = "connection_unavailable"
		}
		return pendingSEOReleaseObservation(tx, op, reason)
	}
	var receipt wordpress.ReleaseReceipt
	if prior := op.Summary.Receipt; prior != nil && prior.PostProcessing != "pending" {
		receipt = *prior
	} else {
		receipt, err = client.LookupRelease(ctx, op.Command.Grant.ID)
		if err != nil {
			if !wpReleaseTemporary(err) && !errors.Is(err, wordpress.ErrAbsent) {
				return pendingSEOReleaseObservation(tx, op, "connection_changed")
			}
			return pendingSEOReleaseObservation(tx, op, "receipt_unavailable")
		}
	}
	if !receipt.Matches(op.Command, op.Payload) {
		return pendingSEOReleaseObservation(tx, op, "receipt_mismatch")
	}
	if receipt.PostProcessing == "pending" {
		return storeSEOReleaseObservation(tx, op, "readback_pending", "wordpress_post_processing_pending", &receipt, nil)
	}
	if receipt.PostProcessing == "hooks_uncertain" {
		return storeSEOReleaseObservation(tx, op, "readback_pending", "wordpress_post_hooks_uncertain", &receipt, nil)
	}
	object, err := wpReadReleaseCommandObject(ctx, client, id, receipt.ObjectID, op.Command)
	if err != nil {
		if errors.Is(err, wordpress.ErrConflict) || errors.Is(err, wordpress.ErrAbsent) || errors.Is(err, wordpress.ErrIdentity) {
			return storeSEOReleaseObservation(tx, op, "conflict", "independent_readback_changed", &receipt, nil)
		}
		if !wpReleaseTemporary(err) {
			return storeSEOReleaseObservation(tx, op, "readback_pending", "connection_changed", &receipt, nil)
		}
		return storeSEOReleaseObservation(tx, op, "readback_pending", "readback_unavailable", &receipt, nil)
	}
	revisionHash := receipt.After
	if op.Command.Contract == wordpress.SEOPublishContract {
		revisionHash = object.Fields.BaseHash()
	}
	evidence := &db.SEOReleaseObservation{URL: object.URL, Version: object.Version, Hash: object.Fields.Hash(),
		Status: object.Fields.Status, Modified: object.Modified, At: time.Now().UTC(), FeaturedMedia: object.Fields.FeaturedMedia}
	if object.Version != receipt.Version || object.RevisionID != receipt.RevisionID || evidence.Hash != receipt.After ||
		object.RevisionID > 0 && object.RevisionFields != revisionHash {
		return storeSEOReleaseObservation(tx, op, "conflict", "independent_readback_changed", &receipt, evidence)
	}
	if op.Command.Media != nil && op.Command.Grant.Action != wordpress.RestoreRelease {
		imports, err := tx.ReleaseMediaReceipts(op)
		if err != nil {
			return nil, err
		}
		for _, asset := range imports {
			if err := client.VerifyImportedMedia(ctx, asset); err != nil {
				if wpReleaseTemporary(err) {
					return storeSEOReleaseObservation(tx, op, "readback_pending", "media_readback_unavailable", &receipt, evidence)
				}
				return storeSEOReleaseObservation(tx, op, "conflict", "media_readback_changed", &receipt, evidence)
			}
		}
	}
	if op.Command.Grant.Action != wordpress.StageDraft {
		page, probeErr := client.ProbeReleasedPage(ctx, op.Command.Path, false)
		verifyReleasedCommandBody(&page, op.Command, op.Command.Fields.Content)
		seoMatches := true
		if op.Command.Contract == wordpress.SEOPublishContract {
			seoMatches = page.VerifyReleaseSEO(op.Command)
		}
		op.Summary.Public = &page
		if probeErr != nil || page.Status != 200 || page.URL != c.Origin+op.Command.Path || page.BodyStatus != "matched" {
			reason := "public_body_" + page.BodyStatus
			if wpReleaseTemporary(probeErr) || page.Status >= 500 {
				reason = "public_page_unavailable"
			}
			return storeSEOReleaseObservation(tx, op, "readback_pending", reason, &receipt, evidence)
		}
		if !seoMatches {
			return storeSEOReleaseObservation(tx, op, "readback_pending", "public_seo_mismatch", &receipt, evidence)
		}
		evidence.PageOptimization, err = tx.ManagedPageOutcome(op, object.Fields.Content)
		if err != nil {
			return nil, err
		}
		op.Summary.Observed = evidence
		if err := tx.RememberPublishedReleaseObject(c, op, object); err != nil {
			return nil, err
		}
	}
	verified, err := storeSEOReleaseObservation(tx, op, "verified", "", &receipt, evidence)
	if err != nil {
		return nil, err
	}
	if op.Command.Grant.Action == wordpress.RestoreRelease {
		parent, err := tx.ReleaseOperation(op.Command.Parent)
		if err != nil {
			return nil, err
		}
		if parent == nil {
			return nil, db.ErrSEOReleaseAuthority
		}
		if err := tx.RecordRelease(parent, "restored", "conditionally_restored", parent.Summary.Receipt, parent.Summary.Observed); err != nil {
			return nil, err
		}
	}
	return verified, tx.ScheduleReleaseMonitoring(verified)
}

func pendingSEOReleaseObservation(tx *db.SEOBridgeTx, op *db.SEOReleaseExecution, reason string) (*db.SEOReleaseExecution, error) {
	if op.Summary.Receipt != nil {
		return storeSEOReleaseObservation(tx, op, "readback_pending", reason, op.Summary.Receipt, op.Summary.Observed)
	}
	return storeSEOReleaseObservation(tx, op, "delivery_unknown", reason, nil, nil)
}

func storeSEOReleaseObservation(tx *db.SEOBridgeTx, op *db.SEOReleaseExecution, status, reason string,
	receipt *wordpress.ReleaseReceipt, evidence *db.SEOReleaseObservation) (*db.SEOReleaseExecution, error) {
	if err := tx.RecordRelease(op, status, reason, receipt, evidence); err != nil {
		return nil, err
	}
	op.Summary.Status, op.Summary.Reason, op.Summary.Receipt, op.Summary.Observed = status, reason, receipt, evidence
	return op, nil
}

func (s *Server) executeSEORelease(ctx context.Context, stage db.SEOClaimedWorkflowStage, token, action string,
	parent *db.SEOReleaseExecution) (*db.SEOReleaseExecution, error) {
	op, fresh, err := s.prepareSEORelease(ctx, stage, token, action, parent)
	if err != nil {
		return nil, err
	}
	if fresh || op.Summary.Status == "reserved" {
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
	if stage.Type == db.SEOTemplatePublishStage {
		return s.runSEOTemplatePublish(ctx, stage, token)
	}
	if stage.Type == db.SEOTemplateVisualStage {
		return s.runSEOTemplateVisual(ctx, stage, token)
	}
	if stage.Type == db.SEOTemplatePreviewStage {
		return s.runSEOTemplatePreview(ctx, stage, token)
	}
	if stage.Type == db.SEOPageCatalogStage {
		return s.runSEOPageCatalog(ctx, stage, token)
	}
	if stage.Type == db.SEOSearchStage {
		return s.runSEOSearchStage(ctx, stage, token)
	}
	if stage.Type == db.SEOImageStage {
		return s.runSEOImageStage(ctx, stage, token)
	}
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
			if err == nil && op != nil && op.Summary.Receipt != nil && op.Summary.Observed != nil && stage.Content.ReleasePolicy.Rollback {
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
		case errors.Is(err, errWPSEOAdapter), errors.Is(err, errWPSEOHead):
			status.Reason = err.Error()
		case errors.Is(err, errWPReleasePilot):
			status.Reason = "wrt30_blocked"
		case errors.Is(err, errWPSourceRecaptured):
			status.Reason = "source_recaptured"
		case errors.Is(err, db.ErrSEOPageUpdateStale):
			status.Reason = "page_update_needs_new_evidence"
		case errors.Is(err, errWPMediaPending):
			status.Reason = "media_import_pending"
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
		case errors.Is(err, errWPManagedIssuesUnresolved):
			status.Status, status.Reason = "unsupported", errWPManagedIssuesUnresolved.Error()
		case wpReleaseTemporary(err):
			status.Reason = "connection_unavailable"
		case err != nil:
			return db.SEOWorkflowOutput{}, err
		default:
			return db.SEOWorkflowOutput{}, db.ErrSEOBridgeState
		}
	}
	problem, retry := "", false
	switch status.Status {
	case "delivery_unknown":
		problem, retry = "wordpress_delivery_unknown", true
	case "readback_pending":
		problem, retry = "wordpress_readback_pending", true
	case "blocked":
		if status.Reason == "connection_unavailable" {
			problem, retry = "wordpress_preflight_unavailable", true
		}
		if status.Reason == "media_import_pending" {
			problem, retry = errWPMediaPending.Error(), true
		}
	case "conflict":
		problem = "wordpress_readback_conflict"
	}
	if retry && (status.Reason == "connection_changed" || status.Reason == "receipt_mismatch" || status.Reason == "wordpress_post_hooks_uncertain") {
		problem, retry = "wordpress_recovery_stopped", false
	}
	if retry && stage.Revision == db.SEOHostMaxAttempts {
		problem, retry = "wordpress_recovery_exhausted", false
	}
	raw, err := json.Marshal(status)
	return db.SEOWorkflowOutput{Result: raw, Error: problem, Retry: retry}, err
}
