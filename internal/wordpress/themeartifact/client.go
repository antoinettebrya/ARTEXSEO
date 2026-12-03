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

// ControlClient talks only to the site-local worker socket configured by the
// trusted deployment service. A template proposal cannot choose its transport.
type ControlClient struct {
	client *http.Client
	policy Policy
	key    []byte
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
	switch resp.StatusCode {
	case http.StatusOK:
		decoder := json.NewDecoder(io.LimitReader(resp.Body, 4096))
		if decoder.Decode(&result) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF ||
			result.Operation != request.Operation || result.Payload != request.Payload ||
			!validDigest(result.Source) || !validDigest(result.Target) {
			return Receipt{}, errors.New("theme deployment worker returned an invalid receipt")
		}
		return result, nil
	case http.StatusNotFound:
		return result, ErrAbsent
	case http.StatusConflict:
		return result, ErrConflict
	case http.StatusForbidden:
		return result, ErrIdentity
	case http.StatusBadRequest:
		return result, ErrScope
	default:
		return result, errors.New("theme deployment worker did not settle the operation")
	}
}
