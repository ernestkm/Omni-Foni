package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"omnifoni/observability"
)

func writeRawNotFound(t *testing.T, w http.ResponseWriter, reason, contentType, body string) {
	t.Helper()
	conn, buf, err := w.(http.Hijacker).Hijack()
	if err != nil {
		t.Error(err)
		return
	}
	defer conn.Close()
	_, _ = fmt.Fprintf(buf, "HTTP/1.1 404 %s\r\nContent-Type: %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		reason, contentType, len(body), body)
	_ = buf.Flush()
}

func TestEndDialogRejectsGenericNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	k := &kamRPC{base: srv.URL, http: srv.Client()}
	if err := k.endDialog(context.Background(), "7", "9"); err == nil {
		t.Fatal("generic 404 must be an error, not a gone dialog")
	}
}

func TestEndDialogAcceptsDialogNotFoundStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeRawNotFound(t, w, "Dialog not found", "application/json", `{}`)
	}))
	defer srv.Close()

	k := &kamRPC{base: srv.URL, http: srv.Client()}
	if err := k.endDialog(context.Background(), "7", "9"); err != nil {
		t.Fatalf("dialog-gone 404 should mean gone, got %v", err)
	}
}

func TestEndDialogAcceptsDialogNotFoundJSONError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeRawNotFound(t, w, "Not Found", "application/json", `{"error":{"message":"Dialog not found (7/9)"}}`)
	}))
	defer srv.Close()

	k := &kamRPC{base: srv.URL, http: srv.Client()}
	if err := k.endDialog(context.Background(), "7", "9"); err != nil {
		t.Fatalf("dialog-gone JSON 404 should mean gone, got %v", err)
	}
}

func TestEndDialogRejectsMalformedCoordinates(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("malformed coordinates must not reach kamailio")
	}))
	defer srv.Close()

	k := &kamRPC{base: srv.URL, http: srv.Client()}
	err := k.endDialog(context.Background(), `7],"x":1`, "9")
	if err == nil {
		t.Fatal("malformed h_entry must be rejected")
	}
	if !strings.Contains(err.Error(), "h_entry") {
		t.Fatalf("want h_entry error, got %v", err)
	}
}

func TestEndDialogSendsNumericParams(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		body = string(b)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","result":{},"id":1}`))
	}))
	defer srv.Close()

	k := &kamRPC{base: srv.URL, http: srv.Client()}
	if err := k.endDialog(context.Background(), "7", "9"); err != nil {
		t.Fatal(err)
	}
	var req struct {
		Method string  `json:"method"`
		Params []int64 `json:"params"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("invalid JSON-RPC body %q: %v", body, err)
	}
	if req.Method != "dlg.end_dlg" || len(req.Params) != 2 || req.Params[0] != 7 || req.Params[1] != 9 {
		t.Fatalf("unexpected JSON-RPC params: %q", body)
	}
}

func TestFacadeClientPropagatesRequestID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(r.Header.Get("x-request-id"))
	}))
	defer srv.Close()

	f := &facadeClient{base: srv.URL, http: srv.Client()}
	ctx := observability.WithRequestID(context.Background(), "req-42")
	var got string
	if err := f.do(ctx, http.MethodGet, "/", nil, &got); err != nil {
		t.Fatal(err)
	}
	if got != "req-42" {
		t.Fatalf("want req-42, got %q", got)
	}
}

func TestEndDialogPropagatesRequestID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","result":{},"id":1}`))
		if strings.TrimSpace(r.Header.Get("x-request-id")) == "" {
			t.Error("missing request id header")
		}
	}))
	defer srv.Close()

	k := &kamRPC{base: srv.URL, http: srv.Client()}
	ctx := observability.WithRequestID(context.Background(), "req-43")
	if err := k.endDialog(ctx, "7", "9"); err != nil {
		t.Fatal(err)
	}
}

func TestFacadeAnswerRetriesWithOriginalTimestamp(t *testing.T) {
	var mu sync.Mutex
	var seen []int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/answer" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req struct {
			AnsweredAtMs int64 `json:"answered_at_ms"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		seen = append(seen, req.AnsweredAtMs)
		n := len(seen)
		mu.Unlock()
		if n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"answered": true})
	}))
	defer srv.Close()

	f := &facadeClient{base: srv.URL, http: srv.Client(), answerAttempts: 3, answerBackoff: time.Millisecond}
	answered, err := f.answer(context.Background(), "sw-1", 171234)
	if err != nil || !answered {
		t.Fatalf("answer = (%t, %v), want (true,nil)", answered, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 3 {
		t.Fatalf("want 3 attempts, got %d", len(seen))
	}
	for i, at := range seen {
		if at != 171234 {
			t.Fatalf("attempt %d sent timestamp %d, want original 171234", i, at)
		}
	}
}

func TestFacadeAnswerStopsAfterBoundedAttempts(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	f := &facadeClient{base: srv.URL, http: srv.Client(), answerAttempts: 3, answerBackoff: time.Millisecond}
	if _, err := f.answer(context.Background(), "sw-1", 1); err == nil {
		t.Fatal("want error after exhausted attempts")
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 3 {
		t.Fatalf("want 3 bounded attempts, got %d", calls)
	}
}

func TestFacadeAnswerHonoursTotalBudget(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	f := &facadeClient{
		base: srv.URL, http: srv.Client(),
		answerAttempts: 1000, answerBackoff: 20 * time.Millisecond, answerBudget: 50 * time.Millisecond,
	}
	start := time.Now()
	if _, err := f.answer(context.Background(), "sw-1", 1); err == nil {
		t.Fatal("want error when the budget is exhausted")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("answer retry exceeded its total bound: %v", elapsed)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls >= 1000 {
		t.Fatalf("budget did not bound attempts: %d", calls)
	}
}

func TestFacadeStopSendsOutcome(t *testing.T) {
	var mu sync.Mutex
	var got map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		mu.Lock()
		got = body
		mu.Unlock()
		_, _ = w.Write([]byte(`{"stopped":true}`))
	}))
	defer srv.Close()

	f := &facadeClient{base: srv.URL, http: srv.Client()}
	stopped, err := f.stop(context.Background(), "sw-9", stopOutcome{Reason: "busy", AnswerState: "unanswered"})
	if err != nil || !stopped {
		t.Fatalf("stop = (%t, %v)", stopped, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if got["call_id"] != "sw-9" || got["reason"] != "busy" || got["answer_state"] != "unanswered" {
		t.Fatalf("unexpected stop payload: %+v", got)
	}
}
