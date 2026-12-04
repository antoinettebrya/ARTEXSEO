package themeartifact

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const RemoteControlContract = "WordPressThemeRemoteControl@1"
const OperationObservationContract = "WordPressThemeOperationObservation@1"

var ErrObservationUnsupported = errors.New("theme worker does not expose atomic operation observation")

const remoteControlPath = "/theme-control"
const maxRemoteRequest = maxControlRequest
const maxRemoteResponse = 8 << 20
const maxRemoteReplayEntries = 4096

type RemoteScope struct {
	Installation string `json:"installation_id"`
	Worker       string `json:"worker_id"`
}

func (s RemoteScope) Valid() bool {
	return canonicalUUID(s.Installation) && siteID.MatchString(s.Worker)
}

type WorkerInfo struct {
	Contract       string      `json:"contract_version"`
	Scope          RemoteScope `json:"scope"`
	Site           string      `json:"site_id"`
	Theme          string      `json:"stylesheet"`
	Revision       int         `json:"policy_revision"`
	CurrentVersion string      `json:"current_manifest_sha256"`
	ObservedAt     time.Time   `json:"observed_at,omitempty"`
}

// OperationObservation is one locked Worker read. A nil receipt means that
// the bound operation had no durable receipt at the observed generation.
type OperationObservation struct {
	Contract  string     `json:"contract_version"`
	Worker    WorkerInfo `json:"worker"`
	Operation string     `json:"operation_id"`
	Payload   string     `json:"payload_sha256"`
	Receipt   *Receipt   `json:"receipt,omitempty"`
}

// RemoteSigningKey allows an explicit, time-bounded HMAC rotation overlap.
// Established receipts remain accessible using the current key.
type RemoteSigningKey struct {
	Key        []byte
	ValidUntil time.Time
}

type remoteRequest struct {
	Contract  string         `json:"contract_version"`
	Scope     RemoteScope    `json:"scope"`
	ID        string         `json:"request_id"`
	Issued    time.Time      `json:"issued_at"`
	Revision  int            `json:"policy_revision"`
	Control   ControlRequest `json:"control"`
	Paths     []string       `json:"source_files,omitempty"`
	Signature string         `json:"signature,omitempty"`
}

type remoteResponse struct {
	Contract    string                `json:"contract_version"`
	Scope       RemoteScope           `json:"scope"`
	ID          string                `json:"request_id"`
	Receipt     *Receipt              `json:"receipt,omitempty"`
	Info        *WorkerInfo           `json:"info,omitempty"`
	Source      *SourceSnapshot       `json:"source,omitempty"`
	Observation *OperationObservation `json:"observation,omitempty"`
}

func canonicalUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func (r remoteRequest) signature(key []byte) ([]byte, error) {
	r.Signature = ""
	raw, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(raw)
	return mac.Sum(nil), nil
}

func (r remoteRequest) authorize(policy Policy, scope RemoteScope, key []byte, now time.Time) error {
	if r.Contract != RemoteControlContract || r.Scope != scope || r.Revision != policy.Revision ||
		!canonicalUUID(r.ID) || r.Issued.IsZero() || r.Issued.After(now.Add(5*time.Second)) ||
		!now.Before(r.Control.Expires) || !r.Control.Expires.After(r.Issued) || r.Control.Expires.Sub(r.Issued) > time.Minute ||
		r.Control.Site != policy.Site || r.Control.Theme != policy.Theme || r.Control.Contract != ControlContract {
		return ErrIdentity
	}
	proof, err := hex.DecodeString(r.Signature)
	want, signatureErr := r.signature(key)
	if err != nil || signatureErr != nil || !hmac.Equal(want, proof) {
		return ErrIdentity
	}
	switch r.Control.Action {
	case "observe":
		if !opaqueID.MatchString(r.Control.Operation) || !validDigest(r.Control.Payload) ||
			r.Control.Proof != "" || r.Control.Artifact != nil || len(r.Paths) != 0 {
			return ErrScope
		}
	case "info", "source":
		if r.Control.Operation != "" || r.Control.Payload != "" || r.Control.Proof != "" || r.Control.Artifact != nil ||
			r.Control.Action == "info" && len(r.Paths) != 0 ||
			r.Control.Action == "source" && !validSourcePaths(r.Paths) {
			return ErrScope
		}
	default:
		if len(r.Paths) != 0 || !validDigest(r.Control.Payload) {
			return ErrScope
		}
		return r.Control.authorize(policy, key, now)
	}
	return nil
}

type remoteReplayWindow struct {
	mu       sync.Mutex
	seen     map[string]time.Time
	earliest time.Time
}

func (replay *remoteReplayWindow) accept(id string, expires, now time.Time) bool {
	replay.mu.Lock()
	defer replay.mu.Unlock()
	if !replay.earliest.After(now) {
		replay.earliest = time.Time{}
		for key, until := range replay.seen {
			if !until.After(now) {
				delete(replay.seen, key)
			} else if replay.earliest.IsZero() || until.Before(replay.earliest) {
				replay.earliest = until
			}
		}
	}
	if _, duplicate := replay.seen[id]; duplicate || len(replay.seen) >= maxRemoteReplayEntries {
		return false
	}
	replay.seen[id] = expires
	if replay.earliest.IsZero() || expires.Before(replay.earliest) {
		replay.earliest = expires
	}
	return true
}

// RemoteHandler adds mTLS and an installation-scoped signed envelope to the
// same site-local store. The listener must verify client certificates.
func (s Store) RemoteHandler(scope RemoteScope, previous ...RemoteSigningKey) (http.Handler, error) {
	if !scope.Valid() || !siteID.MatchString(s.Policy.Site) || !slug.MatchString(s.Policy.Theme) ||
		s.Policy.Revision < 1 || len(s.Key) != 32 || len(previous) > 1 {
		return nil, ErrIdentity
	}
	s.Key = bytes.Clone(s.Key)
	var prior RemoteSigningKey
	if len(previous) == 1 {
		prior = previous[0]
		if len(prior.Key) != 32 || prior.ValidUntil.IsZero() {
			return nil, ErrIdentity
		}
		prior.Key = bytes.Clone(prior.Key)
	}
	if err := s.bindRemoteScope(scope); err != nil {
		return nil, err
	}
	replay := remoteReplayWindow{seen: make(map[string]time.Time)}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		if req.Method != http.MethodPost || req.URL.Path != remoteControlPath || req.URL.RawQuery != "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if req.TLS == nil || len(req.TLS.VerifiedChains) == 0 {
			writeControlError(w, http.StatusForbidden, "invalid_authorization")
			return
		}
		defer req.Body.Close()
		var packet remoteRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, req.Body, maxRemoteRequest))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&packet) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
			writeControlError(w, http.StatusBadRequest, "invalid_packet")
			return
		}
		now := time.Now().UTC()
		worker := s
		err := packet.authorize(worker.Policy, scope, worker.Key, now)
		if errors.Is(err, ErrIdentity) && now.Before(prior.ValidUntil) {
			worker.Key = prior.Key
			err = packet.authorize(worker.Policy, scope, worker.Key, now)
		}
		if err != nil {
			reason := "invalid_authorization"
			if errors.Is(err, ErrScope) {
				reason = "remote_scope_rejected"
			}
			writeControlError(w, http.StatusForbidden, reason)
			return
		}
		if !replay.accept(packet.ID, packet.Control.Expires, now) {
			writeControlError(w, http.StatusConflict, "request_replay_or_window_full")
			return
		}
		response := remoteResponse{Contract: RemoteControlContract, ID: packet.ID, Scope: scope}
		switch packet.Control.Action {
		case "info":
			version, observedAt, err := worker.activeVersion()
			if err != nil {
				writeControlResult(w, Receipt{}, err)
				return
			}
			response.Info = &WorkerInfo{Contract: RemoteControlContract, Scope: scope, Site: s.Policy.Site,
				Theme: s.Policy.Theme, Revision: s.Policy.Revision, CurrentVersion: version, ObservedAt: observedAt}
		case "observe":
			snapshot, err := worker.observeOperation(packet.Control.Operation, packet.Control.Payload)
			if err != nil {
				writeControlResult(w, Receipt{}, err)
				return
			}
			response.Observation = &OperationObservation{Contract: OperationObservationContract,
				Worker: WorkerInfo{Contract: RemoteControlContract, Scope: scope, Site: s.Policy.Site,
					Theme: s.Policy.Theme, Revision: s.Policy.Revision, CurrentVersion: snapshot.Version, ObservedAt: snapshot.ObservedAt},
				Operation: packet.Control.Operation, Payload: packet.Control.Payload, Receipt: snapshot.Receipt}
		case "source":
			source, err := worker.Source(packet.Paths)
			if err != nil {
				writeControlResult(w, Receipt{}, err)
				return
			}
			response.Source = &source
		default:
			// The request nonce is scoped to the TLS listener lifetime.
			// After a restart the durable receipt and CAS still prevent
			// replaying an already applied or restored mutation.
			receipt, err := worker.executeControl(packet.Control, now)
			if err != nil {
				writeControlResult(w, receipt, err)
				return
			}
			response.Receipt = &receipt
		}
		_ = json.NewEncoder(w).Encode(response)
	}), nil
}

// Persist the installation binding independently of rotating TLS and signing
// keys so a replacement worker cannot accidentally reuse another site's store.
func (s Store) bindRemoteScope(scope RemoteScope) error {
	type identity struct {
		Scope RemoteScope `json:"scope"`
		Site  string      `json:"site_id"`
		Theme string      `json:"stylesheet"`
	}
	binding := identity{Scope: scope, Site: s.Policy.Site, Theme: s.Policy.Theme}
	return s.locked(func(root *os.Root) error {
		const filename = ".remote-scope.json"
		raw, err := readLimit(root, filename, 4096)
		if err == nil {
			var enrolled identity
			if json.Unmarshal(raw, &enrolled) != nil || enrolled != binding {
				return ErrIdentity
			}
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		raw, err = json.Marshal(binding)
		if err != nil {
			return err
		}
		const pending = ".remote-scope-pending"
		if err := writeSynced(root, pending, raw, 0600); err != nil {
			return err
		}
		if err := root.Rename(pending, filename); err != nil {
			return err
		}
		return syncDir(root, ".")
	})
}

func (s Store) activeVersion() (string, time.Time, error) {
	var version string
	var observedAt time.Time
	err := s.locked(func(root *os.Root) error {
		var err error
		version, err = current(root)
		if err != nil {
			return err
		}
		_, err = verifyVersion(root, version)
		observedAt = time.Now().UTC()
		return err
	})
	return version, observedAt, err
}

func NewRemoteControlClient(endpoint string, policy Policy, key []byte, scope RemoteScope, config *tls.Config) (ControlClient, error) {
	address, err := url.Parse(endpoint)
	if err != nil || address.Scheme != "https" || address.Hostname() == "" || address.User != nil || address.Opaque != "" ||
		address.RawQuery != "" || address.ForceQuery || address.Fragment != "" ||
		address.Path != "" && address.Path != "/" || address.RawPath != "" ||
		!siteID.MatchString(policy.Site) || !slug.MatchString(policy.Theme) || policy.Revision < 1 ||
		len(key) != 32 || !scope.Valid() || config == nil || config.InsecureSkipVerify ||
		config.RootCAs == nil || len(config.Certificates) == 0 ||
		config.ServerName != "" && !strings.EqualFold(config.ServerName, address.Hostname()) {
		return ControlClient{}, ErrIdentity
	}
	tlsConfig := config.Clone()
	tlsConfig.MinVersion = tls.VersionTLS13
	tlsConfig.ServerName = address.Hostname()
	address.Path = remoteControlPath
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConfig, TLSHandshakeTimeout: 5 * time.Second},
		Timeout: 30 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	return ControlClient{client: client, policy: policy, key: bytes.Clone(key), remoteURL: address.String(), scope: scope}, nil
}

func (c ControlClient) Info(ctx context.Context) (WorkerInfo, error) {
	var info WorkerInfo
	response, err := c.remoteCall(ctx, c.makeRequest("info", "", ""), nil)
	if err != nil {
		return info, err
	}
	if response.Info == nil || response.Source != nil || response.Receipt != nil {
		return info, ErrIdentity
	}
	info = *response.Info
	if info.Contract != RemoteControlContract || info.Site != c.policy.Site || info.Theme != c.policy.Theme ||
		info.Revision != c.policy.Revision || info.Scope != c.scope || !validDigest(info.CurrentVersion) {
		return WorkerInfo{}, ErrIdentity
	}
	return info, nil
}

func (c ControlClient) ObserveOperation(ctx context.Context, operation, payload string) (OperationObservation, error) {
	if !opaqueID.MatchString(operation) || !validDigest(payload) {
		return OperationObservation{}, ErrIdentity
	}
	request := c.makeRequest("observe", operation, payload)
	response, err := c.remoteCall(ctx, request, nil)
	if err != nil {
		return OperationObservation{}, err
	}
	if response.Observation == nil || response.Info != nil || response.Source != nil || response.Receipt != nil {
		return OperationObservation{}, ErrIdentity
	}
	observed := *response.Observation
	worker := observed.Worker
	if observed.Contract != OperationObservationContract || observed.Operation != operation || observed.Payload != payload ||
		worker.Contract != RemoteControlContract || worker.Scope != c.scope || worker.Site != c.policy.Site ||
		worker.Theme != c.policy.Theme || worker.Revision != c.policy.Revision || !validDigest(worker.CurrentVersion) ||
		worker.ObservedAt.IsZero() || observed.Receipt != nil &&
		(!validControlReceipt(*observed.Receipt, request) || !validStoredReceiptState(observed.Receipt.State)) {
		return OperationObservation{}, ErrIdentity
	}
	return observed, nil
}

func (c ControlClient) Source(ctx context.Context, paths []string) (SourceSnapshot, error) {
	var source SourceSnapshot
	if !validSourcePaths(paths) || slices.ContainsFunc(paths, func(p string) bool { return !slices.Contains(c.policy.Files, p) }) {
		return source, ErrScope
	}
	response, err := c.remoteCall(ctx, c.makeRequest("source", "", ""), paths)
	if err != nil {
		return source, err
	}
	if response.Source == nil || response.Info != nil || response.Receipt != nil {
		return source, ErrIdentity
	}
	source = *response.Source
	version, err := Manifest(source.Manifest)
	if err != nil || version != source.Version || len(source.Sources) != len(paths) {
		return SourceSnapshot{}, ErrIdentity
	}
	for _, file := range paths {
		body, exists := source.Sources[file]
		if !exists || len(body) > maxFileBytes || !slices.Contains(source.Manifest, File{Path: file, Hash: Digest([]byte(body))}) {
			return SourceSnapshot{}, ErrIdentity
		}
	}
	return source, nil
}

func (c ControlClient) remoteCall(ctx context.Context, control ControlRequest, paths []string) (remoteResponse, error) {
	var response remoteResponse
	if c.client == nil || c.remoteURL == "" {
		return response, ErrIdentity
	}
	packet := remoteRequest{Contract: RemoteControlContract, Scope: c.scope, ID: uuid.NewString(),
		Issued: time.Now().UTC(), Revision: c.policy.Revision, Control: control, Paths: paths}
	proof, err := packet.signature(c.key)
	if err != nil {
		return response, err
	}
	packet.Signature = hex.EncodeToString(proof)
	raw, err := json.Marshal(packet)
	if err != nil {
		return response, err
	}
	if len(raw) > maxRemoteRequest {
		return response, ErrScope
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.remoteURL, bytes.NewReader(raw))
	if err != nil {
		return response, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return response, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusForbidden {
		var failure struct {
			Reason string `json:"reason"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&failure)
		switch {
		case control.Action == "observe" && resp.StatusCode == http.StatusForbidden && failure.Reason == "invalid_authorization":
			// Earlier workers reject the new action as unknown. Preserve
			// authentication on each compatibility read.
			return response, ErrObservationUnsupported
		case resp.StatusCode == http.StatusForbidden && failure.Reason == "remote_scope_rejected":
			return response, ErrScope
		case resp.StatusCode == http.StatusConflict && failure.Reason == "source_changed":
			return response, ErrConflict
		case resp.StatusCode == http.StatusConflict:
			return response, errors.New("theme worker did not accept the control request")
		}
	}
	if err := controlHTTPError(resp.StatusCode); err != nil {
		return response, err
	}
	limited := &io.LimitedReader{R: resp.Body, N: maxRemoteResponse + 1}
	dec := json.NewDecoder(limited)
	dec.DisallowUnknownFields()
	if dec.Decode(&response) != nil || dec.Decode(new(json.RawMessage)) != io.EOF || limited.N <= 0 ||
		response.Contract != RemoteControlContract || response.ID != packet.ID || response.Scope != c.scope ||
		(control.Action == "observe") != (response.Observation != nil) {
		return remoteResponse{}, ErrIdentity
	}
	return response, nil
}
