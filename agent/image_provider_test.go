package agent

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOpenAIImageProviderSendsBytesToIndependentVisionRoute(t *testing.T) {
	source := []byte("provider-image-fixture")
	sanitized := []byte("final-webp-fixture")
	var generated, reviewed atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-Id", "upstream-"+r.Header.Get("X-Client-Request-Id"))
		if r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("Idempotency-Key") != "" || r.Method != http.MethodPost {
			t.Errorf("unexpected image profile request metadata")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/v1/images/generations":
			generated.Add(1)
			if !bytes.Contains(body, []byte(`"model":"image-model"`)) ||
				!bytes.Contains(body, []byte(`"size":"1536x1024"`)) ||
				!bytes.Contains(body, []byte(`"n":1`)) {
				t.Errorf("wrong generation request: %s", body)
			}
			fmt.Fprintf(w, `{"data":[{"b64_json":%q}]}`, base64.StdEncoding.EncodeToString(source))
		case "/v1/chat/completions":
			reviewed.Add(1)
			if !bytes.Contains(body, []byte(`"model":"vision-model"`)) ||
				!bytes.Contains(body, []byte("data:image/webp;base64,"+base64.StdEncoding.EncodeToString(sanitized))) ||
				bytes.Contains(body, []byte(base64.StdEncoding.EncodeToString(source))) {
				t.Errorf("visual profile did not receive the sanitized image")
			}
			if err := json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{
				"finish_reason": "stop", "message": map[string]string{"content": `{"status":"passed","reason":"matches","alt":"diagram"}`},
			}}, "usage": map[string]int{"prompt_tokens": 24, "completion_tokens": 13}}); err != nil {
				t.Errorf("send review: %v", err)
			}
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	gen, err := ConfigFrom("openai", "image-model", upstream.URL+"/v1/", "fixture", "").NewImageProvider()
	if err != nil {
		t.Fatal(err)
	}
	raw, remote, err := gen.Generate(t.Context(), "gen", "create", "1536x1024", 128)
	if err != nil || !bytes.Equal(raw, source) || remote != "upstream-gen" {
		t.Fatalf("unexpected image result: %v %q %v", raw, remote, err)
	}
	vision, err := ConfigFrom("openai", "vision-model", upstream.URL+"/v1", "fixture", "").NewImageProvider()
	if err != nil {
		t.Fatal(err)
	}
	verdict, err := vision.Review(t.Context(), "qa", "review", sanitized, 512)
	if err != nil || verdict.ID != "upstream-qa" || verdict.InputTokens != 24 || verdict.OutputTokens != 13 ||
		!strings.Contains(verdict.Text, `"status":"passed"`) || generated.Load() != 1 || reviewed.Load() != 1 {
		t.Fatalf("unexpected visual response or call count: %+v %v", verdict, err)
	}
}

func TestOpenAIImageProviderDoesNotReplayUncertainDelivery(t *testing.T) {
	for _, tc := range []struct {
		code                    int
		unknown, retry, charged bool
	}{
		{http.StatusTemporaryRedirect, true, false, false},
		{http.StatusBadGateway, true, false, false},
		{http.StatusTooManyRequests, false, true, false},
		{http.StatusUnauthorized, false, true, false},
		{http.StatusPaymentRequired, false, true, false},
		{http.StatusForbidden, false, true, false},
		{http.StatusBadRequest, false, false, false},
		{http.StatusOK, false, false, true},
	} {
		t.Run(http.StatusText(tc.code), func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tc.code == http.StatusTemporaryRedirect {
					w.Header().Set("Location", "/v1/should-not-follow")
				}
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, `{"data":[{"url":"https://out-of-profile.example/asset.png"}]}`)
			}))
			defer upstream.Close()
			p, err := ConfigFrom("openai", "image-fixture", upstream.URL+"/v1", "fixture", "").NewImageProvider()
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = p.Generate(t.Context(), "once", "generate once", "1024x1024", 4096)
			var failure *ImageCallError
			if !errors.As(err, &failure) || failure.Unknown != tc.unknown || failure.Retry != tc.retry || failure.Charged != tc.charged || calls.Load() != 1 {
				t.Fatalf("unexpected provider retry or delivery state: %v, calls=%d", err, calls.Load())
			}
		})
	}
}
