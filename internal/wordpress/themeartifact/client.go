package themeartifact

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"time"
)

// ControlClient uses an operator-configured site-local socket or mTLS
// endpoint. Template proposals cannot choose their transport.
type ControlClient struct {
	client    *http.Client
	policy    Policy
	key       []byte
	remoteURL string
	scope     RemoteScope
}

func NewControlClient(socket string, policy Policy, key []byte) (ControlClient, error) {
	if !filepath.IsAbs(socket) || policy.Site == "" || policy.Theme == "" || policy.Revision < 1 || len(key) != 32 {
		return ControlClient{}, ErrIdentity
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", socket)
	}}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	return ControlClient{client: client, policy: policy, key: bytes.Clone(key)}, nil
}

func (c ControlClient) Apply(ctx context.Context, artifact Artifact, proof string) (Receipt, error) {
	raw, err := json.Marshal(artifact)
	if err != nil {
		return Receipt{}, err
	}
	request := c.makeRequest("apply", artifact.ID, Digest(raw))
	request.Artifact, request.Proof = &artifact, proof
	return c.call(ctx, request)
}

func (c ControlClient) Status(ctx context.Context, operation, payload string) (Receipt, error) {
	request := c.makeRequest("status", operation, payload)
	request.Proof = hex.EncodeToString(request.digest(c.key))
	return c.call(ctx, request)
}

func (c ControlClient) Restore(ctx context.Context, operation, payload string) (Receipt, error) {
	request := c.makeRequest("restore", operation, payload)
	request.Proof = hex.EncodeToString(request.digest(c.key))
	return c.call(ctx, request)
}

func (c ControlClient) makeRequest(action, operation, payload string) ControlRequest {
	return ControlRequest{Contract: ControlContract, Action: action, Site: c.policy.Site, Theme: c.policy.Theme,
		Operation: operation, Payload: payload, Expires: time.Now().UTC().Add(45 * time.Second)}
}

func (c ControlClient) call(ctx context.Context, request ControlRequest) (Receipt, error) {
	var result Receipt
	if c.client == nil || !opaqueID.MatchString(request.Operation) || !validDigest(request.Payload) {
		return result, ErrIdentity
	}
	if c.remoteURL != "" {
		response, err := c.remoteCall(ctx, request, nil)
		if err != nil {
			return result, err
		}
		if response.Receipt == nil || response.Info != nil || response.Source != nil || !validControlReceipt(*response.Receipt, request) {
			return result, ErrIdentity
		}
		return *response.Receipt, nil
	}
	raw, err := json.Marshal(request)
	if err != nil {
		return result, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://theme-control.internal/theme-control", bytes.NewReader(raw))
	if err != nil {
		return result, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return result, err
	}
	defer resp.Body.Close()
	if err := controlHTTPError(resp.StatusCode); err != nil {
		return result, err
	}
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 4096))
	if decoder.Decode(&result) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF || !validControlReceipt(result, request) {
		return Receipt{}, errors.New("theme deployment worker returned an invalid receipt")
	}
	return result, nil
}

func validControlReceipt(receipt Receipt, request ControlRequest) bool {
	return receipt.Operation == request.Operation && receipt.Payload == request.Payload &&
		validDigest(receipt.Source) && validDigest(receipt.Target)
}

func controlHTTPError(status int) error {
	switch status {
	case http.StatusOK:
		return nil
	case http.StatusNotFound:
		return ErrAbsent
	case http.StatusConflict:
		return ErrConflict
	case http.StatusForbidden:
		return ErrIdentity
	case http.StatusBadRequest:
		return ErrScope
	default:
		return errors.New("theme deployment worker did not settle the operation")
	}
}
