// Package searchsync collects read-only evidence from the configured search data providers.
package searchsync

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
)

const maxResponseBytes = 8 << 20

// HTTPOptions is set by the application, never by a site connection. The
// endpoint overrides allow local acceptance tests to use the production clients.
type HTTPOptions struct {
	Client   *http.Client
	BaseURL  string
	TokenURL string
	PageSize int // Search Console only
}

// ProviderError contains stable, log-safe metadata. Provider messages and
// HTTP error bodies may echo credentials or input and are never propagated.
type ProviderError struct {
	Code       string `json:"code"`
	HTTPStatus int    `json:"http_status,omitempty"`
	TaskStatus int    `json:"task_status,omitempty"`
	TaskID     string `json:"task_id,omitempty"`
	Retryable  bool   `json:"retryable,omitempty"`
	Unknown    bool   `json:"unknown,omitempty"`
	CostMicros *int64 `json:"cost_micro_usd,omitempty"`
}

func (e *ProviderError) Error() string { return e.Code }

func providerHTTPClient(options HTTPOptions) *http.Client {
	client := &http.Client{}
	if options.Client != nil {
		*client = *options.Client
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if client.Timeout <= 0 {
		client.Timeout = 40 * time.Second
	}
	return client
}

func providerEndpoint(override, fallback string) (string, error) {
	if override == "" {
		return fallback, nil
	}
	u, err := url.Parse(override)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.RawPath != "" || u.Opaque != "" {
		return "", &ProviderError{Code: "invalid_provider_endpoint"}
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && (u.Scheme != "http" || ip == nil || !ip.IsLoopback()) {
		return "", &ProviderError{Code: "invalid_provider_endpoint"}
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func validSecret(value string, maxBytes int) bool {
	return value != "" && len(value) <= maxBytes && strings.TrimSpace(value) == value &&
		!strings.ContainsFunc(value, unicode.IsControl)
}

func providerDecode(ctx context.Context, client *http.Client, req *http.Request, provider string, paid bool, into any) error {
	return providerDecodeWithRejection(ctx, client, req, provider, paid, into, nil)
}

func providerDecodeWithRejection(ctx context.Context, client *http.Client, req *http.Request, provider string, paid bool, into any,
	reject func(*http.Response) error) error {
	// Do not begin a paid operation with an already cancelled task.
	if err := ctx.Err(); err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return providerTransportError(provider, paid, 0)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		if reject != nil {
			return reject(res)
		}
		return providerHTTPError(provider, paid, res.StatusCode)
	}
	if res.ContentLength > maxResponseBytes {
		return &ProviderError{Code: provider + "_response_too_large", HTTPStatus: res.StatusCode, Unknown: paid}
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil {
		return providerTransportError(provider, paid, res.StatusCode)
	}
	if len(body) > maxResponseBytes {
		return &ProviderError{Code: provider + "_response_too_large", HTTPStatus: res.StatusCode, Unknown: paid}
	}
	if err := json.Unmarshal(body, into); err != nil {
		return &ProviderError{Code: provider + "_invalid_response", HTTPStatus: res.StatusCode, Unknown: paid}
	}
	return nil
}

func providerTransportError(provider string, paid bool, code int) error {
	if paid {
		return &ProviderError{Code: provider + "_delivery_unknown", HTTPStatus: code, Unknown: true}
	}
	return &ProviderError{Code: provider + "_unavailable", HTTPStatus: code, Retryable: true}
}

func providerHTTPError(provider string, paid bool, status int) error {
	switch {
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return &ProviderError{Code: provider + "_access_denied", HTTPStatus: status}
	case status == http.StatusPaymentRequired:
		return &ProviderError{Code: provider + "_quota_exceeded", HTTPStatus: status}
	case status == http.StatusTooManyRequests:
		return &ProviderError{Code: provider + "_rate_limited", HTTPStatus: status, Retryable: true}
	case status == http.StatusRequestTimeout, status >= http.StatusInternalServerError:
		return providerTransportError(provider, paid, status)
	default:
		return &ProviderError{Code: provider + "_http_rejected", HTTPStatus: status}
	}
}
