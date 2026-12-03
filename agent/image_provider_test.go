package agent

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/artex/internal/seoimage"
)

func TestOpenAIImageProviderReviewsOrderedWebPFramesOnce(t *testing.T) {
	frame := func(fill color.RGBA) []byte {
		t.Helper()
		raster := image.NewRGBA(image.Rect(0, 0, 8, 6))
		raster.SetRGBA(1, 1, fill)
		var raw bytes.Buffer
		if err := png.Encode(&raw, raster); err != nil {
			t.Fatal(err)
		}
		asset, err := seoimage.Sanitize(raw.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		return asset.Data
	}
	frames := []ImageReviewFrame{
		{Label: "/guide/ 1440px", WebP: frame(color.RGBA{R: 255, A: 255})},
		{Label: "/guide/ 412px", WebP: frame(color.RGBA{G: 255, A: 255})},
	}
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var job struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string             `json:"role"`
				Content []imageReviewBlock `json:"content"`
			} `json:"messages"`
			MaxTokens int `json:"max_tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil ||
			r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost ||
			r.Header.Get("X-Client-Request-Id") != "frame-qa" || r.Header.Get("Idempotency-Key") != "" ||
			job.Model != "visual-frame-fixture" || job.MaxTokens != 256 || len(job.Messages) != 1 {
			t.Errorf("unexpected visual profile request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		msg := job.Messages[0]
		if msg.Role != "user" || len(msg.Content) != 5 || msg.Content[0].Text != "检查公开页面" {
			t.Errorf("wrong visual message: %+v", msg)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for n, frame := range frames {
			label, picture := msg.Content[1+2*n], msg.Content[2+2*n]
			if label.Type != "text" || !strings.Contains(label.Text, frame.Label) || picture.Type != "image_url" ||
				picture.ImageURL == nil || picture.ImageURL.Detail != "high" ||
				picture.ImageURL.URL != "data:image/webp;base64,"+base64.StdEncoding.EncodeToString(frame.WebP) {
				t.Errorf("frame %d lost its viewport label, position, or exact image bytes", n)
			}
		}
		w.Header().Set("X-Request-Id", "fixture-review")
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":"{\"status\":\"passed\"}"}}],"usage":{"prompt_tokens":120,"completion_tokens":8}}`)
	}))
	defer upstream.Close()
	p, err := ConfigFrom("openai", "visual-frame-fixture", upstream.URL+"/v1", "fixture", "").NewImageProvider()
	if err != nil {
		t.Fatal(err)
	}
	result, err := p.ReviewFrames(t.Context(), "frame-qa", "检查公开页面", frames, 256)
	if err != nil || result.ID != "fixture-review" || result.InputTokens != 120 || result.OutputTokens != 8 ||
		result.Text != `{"status":"passed"}` {
		t.Fatalf("unexpected multi-frame result: %+v %v", result, err)
	}
	for _, invalid := range [][]ImageReviewFrame{nil, make([]ImageReviewFrame, MaxImageReviewFrames+1),
		{{Label: "格式错误", WebP: []byte("not a WebP frame")}}, {frames[0], frames[0]},
		{{Label: "超限", WebP: make([]byte, MaxImageReviewFrameBytes+1)}}} {
		_, err := p.ReviewFrames(t.Context(), "frame-qa", "检查公开页面", invalid, 256)
		var failure *ImageCallError
		if !errors.As(err, &failure) || failure.Code != "image_visual_frame_input_invalid" || failure.Charged || failure.Unknown {
			t.Fatalf("invalid frame input was treated as a provider failure: %v", err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("the provider received %d requests for one valid batch", calls.Load())
	}
}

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
		code                               int
		reason                             string
		unknown, retry, alternate, charged bool
	}{
		{http.StatusTemporaryRedirect, "image_delivery_unknown", true, false, false, false},
		{http.StatusBadGateway, "image_delivery_unknown", true, false, false, false},
		{http.StatusTooManyRequests, "image_provider_rate_limited", false, true, false, false},
		{http.StatusUnauthorized, "image_provider_access_denied", false, true, true, false},
		{http.StatusPaymentRequired, "image_provider_billing_unavailable", false, true, true, false},
		{http.StatusForbidden, "image_provider_access_denied", false, true, true, false},
		{http.StatusNotFound, "image_provider_model_unavailable", false, true, true, false},
		{http.StatusBadRequest, "image_provider_invalid_request", false, false, false, false},
		{http.StatusUnprocessableEntity, "image_provider_invalid_request", false, false, false, false},
		{http.StatusOK, "image_provider_response_invalid", false, false, false, true},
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
			if !errors.As(err, &failure) || failure.Code != tc.reason || failure.Unknown != tc.unknown || failure.Retry != tc.retry ||
				failure.AlternateOnly != tc.alternate || failure.Charged != tc.charged || calls.Load() != 1 {
				t.Fatalf("unexpected provider retry or delivery state: %v, calls=%d", err, calls.Load())
			}
		})
	}
}

func TestOpenAIImageProviderRequiresModelEvidenceForCapabilityFallback(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		alternate        bool
	}{
		{"unsupported model", `{"error":{"code":"model_not_supported","param":"model","message":"fixture-sensitive"}}`,
			"image_provider_capability_unsupported", true},
		{"unsupported model value", `{"error":{"code":"unsupported_value","param":"model"}}`,
			"image_provider_capability_unsupported", true},
		{"missing model", `{"error":{"code":"model_not_found"}}`, "image_provider_model_unavailable", true},
		{"unsupported size", `{"error":{"code":"unsupported_value","param":"size"}}`, "image_provider_invalid_request", false},
		{"prose only", `{"error":{"message":"model_not_supported fixture-sensitive"}}`, "image_provider_invalid_request", false},
		{"contradictory parameter", `{"error":{"code":"unsupported_model","param":"size"}}`, "image_provider_invalid_request", false},
		{"oversize", `{"error":{"code":"unsupported_model"}}` + strings.Repeat(" ", 8192), "image_provider_invalid_request", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failure := classifyImageRejection(http.StatusUnprocessableEntity, strings.NewReader(tc.body))
			if failure.Code != tc.want || failure.HTTPStatus != http.StatusUnprocessableEntity || failure.AlternateOnly != tc.alternate ||
				failure.Retry != tc.alternate || failure.Unknown || failure.Charged || strings.Contains(failure.Error(), "fixture-sensitive") {
				t.Fatalf("unexpected rejected request classification: %+v", failure)
			}
		})
	}
}
