package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
)

func TestSEOModelSettingsUseOriginalProfileAndAuth(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		db.SkipPGUnavailable(t, err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		db.SkipPGUnavailable(t, err)
	}
	defer pg.Close()
	if err := pg.InitSecrets(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("seo-r1-test-%d", time.Now().UnixNano())
	const secret = "r1-api-fixture-secret"
	id, err := pg.SaveProfile(&db.LLMProfile{Name: name, Format: "openai-responses", Model: "fixture-model", APIKey: secret})
	if err != nil {
		t.Fatal(err)
	}
	role := fmt.Sprintf("seo_api_%d", id)
	defer func() {
		pg.Exec(`DELETE FROM seo.llm_role_bindings WHERE role_key=$1`, role)
		pg.Exec(`DELETE FROM llm_profile_versions WHERE profile_id=$1`, id)
		if err := pg.DeleteProfile(id); err != nil {
			t.Errorf("clean up test Profile: %v", err)
		}
	}()

	key := []byte("seo-r1-jwt-fixture-not-a-real-key")
	token, err := signJWT(key)
	if err != nil {
		t.Fatal(err)
	}
	handler := (&Server{m: &Manager{pg: pg}, jwtKey: key}).Handler()
	request := func(method, path, body string, auth bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if auth {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatal("Profile credential leaked in an HTTP response")
		}
		return rec
	}
	base := "/api/seo/v1/model-bindings"
	if response := request(http.MethodGet, base, "", false); response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated list status = %d", response.Code)
	}
	original := request(http.MethodGet, "/api/llm/profiles", "", true)
	if original.Code != http.StatusOK || !strings.Contains(original.Body.String(), name) {
		t.Fatalf("original Profile list did not include the saved Profile, status %d", original.Code)
	}
	body := fmt.Sprintf(`{"revision":0,"primary_profile_id":"%d","backup_profile_ids":[]}`, id)
	if response := request(http.MethodPut, base+"/"+role, body, true); response.Code != http.StatusOK {
		t.Fatalf("save status=%d body=%s", response.Code, response.Body.String())
	}
	if response := request(http.MethodPut, base+"/"+role, body, true); response.Code != http.StatusConflict {
		t.Fatalf("stale revision status = %d", response.Code)
	}
	const budget = `{"task_tokens":1000,"stage_tokens":250,"max_output_tokens":100,"timeout_seconds":12}`
	response := request(http.MethodPost, base+"/"+role+"/snapshot", budget, true)
	var snapshot db.SEOModelSnapshot
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &snapshot) != nil ||
		len(snapshot.Candidates) != 1 || snapshot.Candidates[0].ProfileID != id ||
		snapshot.Candidates[0].Provider != "openai-responses" || snapshot.Budget.MaxOutputTokens != 100 {
		t.Fatalf("snapshot status=%d body=%s", response.Code, response.Body.String())
	}
	if response := request(http.MethodPost, fmt.Sprintf("/api/llm/profiles/%d/seo-revoke", id), "", true); response.Code != http.StatusOK {
		t.Fatalf("revoke status=%d body=%s", response.Code, response.Body.String())
	}
	if response := request(http.MethodPost, base+"/"+role+"/snapshot", budget, true); response.Code != http.StatusConflict {
		t.Fatalf("revoked Profile admitted a snapshot, status %d", response.Code)
	}
}
