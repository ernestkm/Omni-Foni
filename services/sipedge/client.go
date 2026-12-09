package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"omnifoni/observability"
)

func instrumentedClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: otelhttp.NewTransport(http.DefaultTransport)}
}

func propagateRequestID(ctx context.Context, req *http.Request) {
	if id := observability.RequestIDFrom(ctx); id != "" {
		req.Header.Set("x-request-id", id)
	}
}

type startReq struct {
	AccountID   string `json:"account_id"`
	Destination string `json:"destination"`
	CLI         string `json:"cli"`
	SourceIP    string `json:"source_ip"`
}

type startResp struct {
	Allowed    bool   `json:"allowed"`
	Reason     string `json:"reason,omitempty"`
	CallID     string `json:"call_id,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	MaxSeconds int64  `json:"max_seconds,omitempty"`
	TargetURI  string `json:"target_uri,omitempty"`
}

// stopOutcome is the terminal metadata sipedge asks switching to record. It is
// stored on the tracked dialog so reaper retries reuse the first request.
type stopOutcome struct {
	Reason      string
	AnswerState string
}

type facade interface {
	start(context.Context, startReq) (startResp, error)
	stop(context.Context, string, stopOutcome) (bool, error)
	answer(context.Context, string, int64) (bool, error)
}

const (
	defaultAnswerAttempts = 3
	defaultAnswerBackoff  = 50 * time.Millisecond
	defaultAnswerBudget   = 750 * time.Millisecond
)

type facadeClient struct {
	base string
	http *http.Client

	// Answer retry knobs; zero values use the defaults above. Tests shrink them.
	answerAttempts int
	answerBackoff  time.Duration
	answerBudget   time.Duration
}

func newFacadeClient(base string) *facadeClient {
	return &facadeClient{base: base, http: instrumentedClient(5 * time.Second)}
}

func (f *facadeClient) start(ctx context.Context, req startReq) (startResp, error) {
	var out startResp
	err := f.do(ctx, http.MethodPost, "/start", req, &out)
	return out, err
}

func (f *facadeClient) stop(ctx context.Context, id string, out stopOutcome) (bool, error) {
	payload := map[string]string{"call_id": id}
	if out.Reason != "" {
		payload["reason"] = out.Reason
	}
	if out.AnswerState != "" {
		payload["answer_state"] = out.AnswerState
	}
	var res struct {
		Stopped bool `json:"stopped"`
	}
	err := f.do(ctx, http.MethodPost, "/stop", payload, &res)
	return res.Stopped, err
}

// answer reports a confirmed SIP answer at the already-captured receive time.
// Retries reuse answeredAtMs so post-dial delay excludes retry time, and the
// whole loop is bounded by answerBudget.
func (f *facadeClient) answer(ctx context.Context, id string, answeredAtMs int64) (bool, error) {
	attempts := f.answerAttempts
	if attempts < 1 {
		attempts = defaultAnswerAttempts
	}
	backoff := f.answerBackoff
	if backoff <= 0 {
		backoff = defaultAnswerBackoff
	}
	budget := f.answerBudget
	if budget <= 0 {
		budget = defaultAnswerBudget
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	payload := map[string]any{"call_id": id, "answered_at_ms": answeredAtMs}
	var out struct {
		Answered bool `json:"answered"`
	}
	var err error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			shift := attempt - 1
			if shift > 10 {
				shift = 10
			}
			select {
			case <-ctx.Done():
				if err == nil {
					err = ctx.Err()
				}
				return false, err
			case <-time.After(backoff << shift):
			}
		}
		if err = f.do(ctx, http.MethodPost, "/answer", payload, &out); err == nil {
			return out.Answered, nil
		}
		if ctx.Err() != nil {
			return false, err
		}
	}
	return false, err
}

func (f *facadeClient) live(ctx context.Context) (map[string]bool, error) {
	var out struct {
		Calls []struct {
			CallID string `json:"call_id"`
		} `json:"calls"`
	}
	if err := f.do(ctx, http.MethodGet, "/live", nil, &out); err != nil {
		return nil, err
	}
	m := make(map[string]bool, len(out.Calls))
	for _, c := range out.Calls {
		m[c.CallID] = true
	}
	return m, nil
}

func (f *facadeClient) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, f.base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	propagateRequestID(ctx, req)
	resp, err := f.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s %s: status %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// kamRPC talks to Kamailio's jsonrpcs HTTP transport.
type kamRPC struct {
	base string
	http *http.Client
}

func (k *kamRPC) endDialog(ctx context.Context, hEntry, hID string) error {
	he, err := strconv.ParseInt(hEntry, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid dialog h_entry %q: %w", hEntry, err)
	}
	hi, err := strconv.ParseInt(hID, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid dialog h_id %q: %w", hID, err)
	}
	body, err := json.Marshal(struct {
		JSONRPC string  `json:"jsonrpc"`
		Method  string  `json:"method"`
		Params  []int64 `json:"params"`
		ID      int     `json:"id"`
	}{JSONRPC: "2.0", Method: "dlg.end_dlg", Params: []int64{he, hi}, ID: 1})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, k.base, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	propagateRequestID(ctx, req)
	resp, err := k.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		if strings.Contains(resp.Status, "Dialog not found") {
			return nil
		}
		var gone struct {
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(b, &gone) == nil && gone.Error != nil &&
			strings.Contains(gone.Error.Message, "Dialog not found") {
			return nil
		}
		return fmt.Errorf("kamailio rpc status 404: %s", strings.TrimSpace(string(b)))
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("kamailio rpc status %d", resp.StatusCode)
	}
	var out struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return err
	}
	if out.Error != nil {
		return fmt.Errorf("kamailio rpc: %s", out.Error.Message)
	}
	return nil
}
