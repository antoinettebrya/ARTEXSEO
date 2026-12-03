package themeartifact

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"
)

const ControlContract = "WordPressThemeControl@1"
const maxControlRequest = 3 << 20

type ControlRequest struct {
	Contract  string    `json:"contract_version"`
	Action    string    `json:"action"`
	Site      string    `json:"site_id"`
	Theme     string    `json:"stylesheet"`
	Operation string    `json:"operation_id"`
	Payload   string    `json:"payload_sha256,omitempty"`
	Expires   time.Time `json:"expires_at"`
	Proof     string    `json:"signature"`
	Artifact  *Artifact `json:"artifact,omitempty"`
}

func (r ControlRequest) digest(key []byte) []byte {
	mac := hmac.New(sha256.New, key)
	for _, part := range []string{ControlContract, r.Action, r.Site, r.Theme, r.Operation, r.Payload, strconv.FormatInt(r.Expires.UnixMilli(), 10)} {
		mac.Write([]byte(part))
		mac.Write([]byte{0})
	}
	return mac.Sum(nil)
}

func (r ControlRequest) authorize(p Policy, key []byte, now time.Time) error {
	if r.Contract != ControlContract || r.Site != p.Site || r.Theme != p.Theme || !opaqueID.MatchString(r.Operation) ||
		len(key) != 32 || !now.Before(r.Expires) || r.Expires.Sub(now) > time.Minute {
		return ErrIdentity
	}
	if r.Action == "apply" {
		if r.Artifact == nil || r.Artifact.ID != r.Operation {
			return ErrIdentity
		}
		body, err := json.Marshal(r.Artifact)
		if err != nil || r.Payload != Digest(body) {
			return ErrIdentity
		}
		return r.Artifact.Authorize(p, key, now, r.Proof)
	}
	if r.Artifact != nil || r.Action != "status" && r.Action != "restore" ||
		r.Action == "restore" && !validDigest(r.Payload) {
		return ErrIdentity
	}
	signature, err := hex.DecodeString(r.Proof)
	if err != nil || !hmac.Equal(r.digest(key), signature) {
		return ErrIdentity
	}
	return nil
}

// Handler serves only the configured site and theme. Bind it to the deployment
// worker's private socket. It can retrieve and restore receipts even if
// WordPress exits before loading its plugins.
func (s Store) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost || r.URL.Path != "/theme-control" || r.URL.RawQuery != "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		defer r.Body.Close()
		var request ControlRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxControlRequest))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&request) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
			writeControlError(w, http.StatusBadRequest, "invalid_packet")
			return
		}
		now := time.Now().UTC()
		if err := request.authorize(s.Policy, s.Key, now); err != nil {
			writeControlError(w, http.StatusForbidden, "invalid_authorization")
			return
		}
		receipt, err := s.executeControl(request, now)
		writeControlResult(w, receipt, err)
	})
}

func (s Store) executeControl(request ControlRequest, now time.Time) (Receipt, error) {
	switch request.Action {
	case "apply":
		return s.Apply(*request.Artifact, request.Proof, now)
	case "status":
		receipt, err := s.Status(request.Operation)
		if err == nil && request.Payload != "" && request.Payload != receipt.Payload {
			err = ErrIdentity
		}
		return receipt, err
	case "restore":
		return s.Restore(request.Operation, request.Payload)
	default:
		return Receipt{}, ErrIdentity
	}
}

func writeControlResult(w http.ResponseWriter, receipt Receipt, err error) {
	switch {
	case err == nil:
		_ = json.NewEncoder(w).Encode(receipt)
	case errors.Is(err, ErrAbsent):
		writeControlError(w, http.StatusNotFound, "receipt_absent")
	case errors.Is(err, ErrConflict):
		writeControlError(w, http.StatusConflict, "source_changed")
	case errors.Is(err, ErrIdentity), errors.Is(err, ErrScope):
		writeControlError(w, http.StatusForbidden, "invalid_authorization")
	default:
		writeControlError(w, http.StatusServiceUnavailable, "deployment_unavailable")
	}
}

func writeControlError(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"reason": code})
}
