package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func fakeIdentity(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/me" {
			http.NotFound(w, r)
			return
		}
		switch r.Header.Get("Authorization") {
		case "Bearer admin":
			writeJSONTest(w, map[string]string{"user_id": "u-1", "email": "a@x", "role": "admin", "tenant_id": "00000000-0000-4000-8000-00000000000a"})
		case "Bearer reseller":
			writeJSONTest(w, map[string]string{"user_id": "u-2", "email": "r@x", "role": "reseller", "tenant_id": "00000000-0000-4000-8000-00000000000b"})
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func writeJSONTest(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func doHTTP(t *testing.T, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestMNOGatewayHTTPOperations(t *testing.T) {
	reset(t)
	h := NewHTTPHandler(pool, testRegistry(newMockAdapter(mockConfig{})),
		testFNORegistry(newMockFNOAdapter(mockConfig{})), newBreakerSet(), fakeIdentity(t).URL)

	if rec := doHTTP(t, h, "GET", "/operations", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous %d, want 401", rec.Code)
	}
	if rec := doHTTP(t, h, "GET", "/operations", "reseller", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("reseller %d, want 403", rec.Code)
	}

	rec := doHTTP(t, h, "POST", "/operations", "admin", map[string]any{
		"mno_code": "mtn", "operation": "activate_subscriber",
		"idempotency_key": "http-1", "subject_id": "27821110000", "payload_json": `{"plan":"prepaid"}`})
	if rec.Code != http.StatusCreated {
		t.Fatalf("submit %d: %s", rec.Code, rec.Body)
	}
	var submitted struct {
		Operation struct {
			RequestID string `json:"request_id"`
			State     string `json:"state"`
		} `json:"operation"`
		Replayed bool `json:"replayed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &submitted); err != nil || submitted.Operation.RequestID == "" {
		t.Fatalf("submit body = %s, %v", rec.Body, err)
	}
	if submitted.Replayed {
		t.Fatal("first submit must not replay")
	}

	// The same idempotency key and payload replays the existing operation.
	rec = doHTTP(t, h, "POST", "/operations", "admin", map[string]any{
		"mno_code": "mtn", "operation": "activate_subscriber",
		"idempotency_key": "http-1", "subject_id": "27821110000", "payload_json": `{"plan":"prepaid"}`})
	if rec.Code != http.StatusCreated || !bytes.Contains(rec.Body.Bytes(), []byte(`"replayed":true`)) {
		t.Fatalf("replay %d: %s", rec.Code, rec.Body)
	}

	if rec := doHTTP(t, h, "GET", "/operations/"+submitted.Operation.RequestID, "admin", nil); rec.Code != http.StatusOK ||
		!bytes.Contains(rec.Body.Bytes(), []byte(`"http-1"`)) {
		t.Fatalf("get %d: %s", rec.Code, rec.Body)
	} else {
		var op struct {
			CreatedAtMs int64 `json:"created_at_ms"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &op); err != nil || op.CreatedAtMs == 0 {
			t.Fatalf("created_at_ms is not a JSON number: %s (%v)", rec.Body, err)
		}
	}
	if rec := doHTTP(t, h, "GET", "/operations?mno_code=mtn&limit=1", "admin", nil); rec.Code != http.StatusOK ||
		!bytes.Contains(rec.Body.Bytes(), []byte(`"operations"`)) {
		t.Fatalf("list %d: %s", rec.Code, rec.Body)
	}
	if rec := doHTTP(t, h, "GET", "/adapters", "admin", nil); rec.Code != http.StatusOK ||
		!bytes.Contains(rec.Body.Bytes(), []byte(`"mtn"`)) {
		t.Fatalf("adapters %d: %s", rec.Code, rec.Body)
	}

	if rec := doHTTP(t, h, "POST", "/operations", "admin", map[string]any{
		"mno_code": "mtn", "operation": "teleport", "idempotency_key": "http-2"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad operation %d, want 400", rec.Code)
	}
	if rec := doHTTP(t, h, "POST", "/operations", "admin", map[string]any{
		"mno_code": "mtn", "operation": "activate_subscriber", "idempotency_key": "http-1",
		"payload_json": `{"plan":"postpaid"}`}); rec.Code != http.StatusConflict {
		t.Fatalf("changed payload %d, want 409", rec.Code)
	}
	if rec := doHTTP(t, h, "GET", "/operations?limit=nope", "admin", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad limit %d, want 400", rec.Code)
	}
}
