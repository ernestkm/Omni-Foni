package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseAccounts(t *testing.T) {
	m := parseAccounts("172.28.0.1=acc-a, 10.0.0.1 = acc-b ,bad")
	if m["172.28.0.1"] != "acc-a" || m["10.0.0.1"] != "acc-b" || len(m) != 2 {
		t.Fatalf("unexpected accounts: %+v", m)
	}
}

func TestSipCode(t *testing.T) {
	cases := map[string]int{
		"ocs_unavailable":     http.StatusServiceUnavailable,
		"routing_unavailable": http.StatusServiceUnavailable,
		"sbc_unavailable":     http.StatusServiceUnavailable,
		"fraud_unavailable":   http.StatusServiceUnavailable,
		"no_rate":             http.StatusServiceUnavailable,
		"internal_error":      http.StatusServiceUnavailable,
		"fraud_destination":   http.StatusForbidden,
		"no_route":            http.StatusForbidden,
		"ip_blocked":          http.StatusForbidden,
		"whatever":            http.StatusServiceUnavailable,
	}
	for reason, want := range cases {
		if got := sipCode(reason); got != want {
			t.Errorf("%s: want %d, got %d", reason, want, got)
		}
	}
}

type fakeFacade struct {
	started           startReq
	stopped           []string
	stopOutcomes      []stopOutcome
	startRes          startResp
	startErr          error
	starts            int
	stopErr           error
	stopCalls         int
	stopAlreadyAbsent bool
	answerAnswered    bool
	answerErr         error
	answerCalls       int
	answeredAt        []int64
}

func (f *fakeFacade) start(ctx context.Context, req startReq) (startResp, error) {
	f.starts++
	f.started = req
	return f.startRes, f.startErr
}
func (f *fakeFacade) stop(ctx context.Context, id string, out stopOutcome) (bool, error) {
	f.stopCalls++
	f.stopped = append(f.stopped, id)
	f.stopOutcomes = append(f.stopOutcomes, out)
	if f.stopErr != nil {
		return false, f.stopErr
	}
	return !f.stopAlreadyAbsent, nil
}
func (f *fakeFacade) answer(ctx context.Context, id string, atMs int64) (bool, error) {
	f.answerCalls++
	f.answeredAt = append(f.answeredAt, atMs)
	return f.answerAnswered, f.answerErr
}

func newTestSipedge(t *testing.T, facade facade) (*httptest.Server, *store) {
	t.Helper()
	st := newStore()
	srv := &sipedgeServer{accounts: map[string]string{"172.28.0.1": "acc-a"}, facade: facade, store: st, decisions: newDecisionCache()}
	hs := httptest.NewServer(srv.handler())
	t.Cleanup(hs.Close)
	return hs, st
}

type gatedFacade struct {
	starts   atomic.Int64
	entered  chan struct{}
	once     sync.Once
	startRes startResp
}

func (f *gatedFacade) start(context.Context, startReq) (startResp, error) {
	f.starts.Add(1)
	f.once.Do(func() { close(f.entered) })
	time.Sleep(25 * time.Millisecond)
	return f.startRes, nil
}

func (f *gatedFacade) stop(context.Context, string, stopOutcome) (bool, error) { return true, nil }

func (f *gatedFacade) answer(context.Context, string, int64) (bool, error) { return true, nil }

func TestInviteAllow(t *testing.T) {
	f := &fakeFacade{startRes: startResp{Allowed: true, CallID: "sw-1", TargetURI: "sip:gw:5060", MaxSeconds: 300}}
	hs, st := newTestSipedge(t, f)

	resp, err := http.Post(hs.URL+"/invite", "text/plain",
		strings.NewReader("ci-1|172.28.0.1|27820000000|27821110000|27821110000|7|9"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("want 200, got %d", resp.StatusCode)
	}
	if f.started.AccountID != "acc-a" || f.started.Destination != "27821110000" {
		t.Fatalf("unexpected start req: %+v", f.started)
	}
	if _, ok := st.get("ci-1"); !ok {
		t.Fatal("call id not tracked")
	}
}

func TestInviteUnknownIP(t *testing.T) {
	f := &fakeFacade{}
	hs, _ := newTestSipedge(t, f)

	resp, err := http.Post(hs.URL+"/invite", "text/plain",
		strings.NewReader("ci-2|10.9.9.9|27820000000|27821110000|27821110000|1|2"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("want 403, got %d", resp.StatusCode)
	}
}

func TestInviteDenyMapping(t *testing.T) {
	for _, tc := range []struct {
		reason string
		code   int
	}{{"fraud_destination", http.StatusForbidden}, {"ocs_unavailable", http.StatusServiceUnavailable}} {
		f := &fakeFacade{startRes: startResp{Allowed: false, Reason: tc.reason}}
		hs, _ := newTestSipedge(t, f)
		resp, err := http.Post(hs.URL+"/invite", "text/plain",
			strings.NewReader("ci-3|172.28.0.1|27820000000|27821110000|27821110000|1|2"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.code {
			t.Fatalf("%s: want %d, got %d", tc.reason, tc.code, resp.StatusCode)
		}
	}
}

func TestByeBeforeInviteCancelsBilling(t *testing.T) {
	f := &fakeFacade{startRes: startResp{Allowed: true, CallID: "sw-cancel", TargetURI: "sip:gw:5060", MaxSeconds: 300}}
	hs, st := newTestSipedge(t, f)

	resp, err := http.Post(hs.URL+"/bye", "text/plain", strings.NewReader("BYE ci-cancel"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	resp, err = http.Post(hs.URL+"/invite", "text/plain",
		strings.NewReader("ci-cancel|172.28.0.1|27820000000|27821110000|27821110000|1|2"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("want 403, got %d", resp.StatusCode)
	}
	if got := string(body); got != "canceled" {
		t.Fatalf("want canceled body, got %q", got)
	}
	if f.starts != 0 {
		t.Fatalf("canceled call must not start billing, got %d starts", f.starts)
	}
	if _, ok := st.get("ci-cancel"); ok {
		t.Fatal("canceled call was tracked")
	}
}

func TestByeStopsCall(t *testing.T) {
	f := &fakeFacade{startRes: startResp{Allowed: true, CallID: "sw-2", TargetURI: "sip:gw:5060", MaxSeconds: 300}}
	hs, st := newTestSipedge(t, f)

	inv, _ := http.Post(hs.URL+"/invite", "text/plain",
		strings.NewReader("ci-4|172.28.0.1|27820000000|27821110000|27821110000|3|4"))
	inv.Body.Close()

	resp, err := http.Post(hs.URL+"/bye", "text/plain", strings.NewReader("BYE ci-4"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(f.stopped) != 1 || f.stopped[0] != "sw-2" {
		t.Fatalf("want stop sw-2, got %+v", f.stopped)
	}
	if _, ok := st.get("ci-4"); ok {
		t.Fatal("call id still tracked after bye")
	}
}

func TestInviteAfterByeDoesNotReplayStaleAllow(t *testing.T) {
	f := &fakeFacade{startRes: startResp{
		Allowed: true, CallID: "sw-stale", TargetURI: "sip:gw:5060", MaxSeconds: 300,
	}}
	hs, _ := newTestSipedge(t, f)
	invite := "ci-stale|172.28.0.1|27820000000|27821110000|27821110000|1|2"

	first, err := http.Post(hs.URL+"/invite", "text/plain", strings.NewReader(invite))
	if err != nil {
		t.Fatal(err)
	}
	if first.StatusCode != http.StatusOK {
		t.Fatalf("first invite: want 200, got %d", first.StatusCode)
	}
	first.Body.Close()

	bye, err := http.Post(hs.URL+"/bye", "text/plain", strings.NewReader("BYE ci-stale"))
	if err != nil {
		t.Fatal(err)
	}
	bye.Body.Close()

	second, err := http.Post(hs.URL+"/invite", "text/plain", strings.NewReader(invite))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(second.Body)
	second.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if second.StatusCode != http.StatusForbidden || string(body) != "canceled" {
		t.Fatalf("want 403 canceled, got %d %q", second.StatusCode, body)
	}
}

func TestByeStopFailureLeavesPendingEntry(t *testing.T) {
	f := &fakeFacade{
		startRes: startResp{Allowed: true, CallID: "sw-retry", TargetURI: "sip:gw:5060", MaxSeconds: 300},
		stopErr:  errors.New("facade down"),
	}
	hs, st := newTestSipedge(t, f)

	inv, err := http.Post(hs.URL+"/invite", "text/plain",
		strings.NewReader("ci-retry|172.28.0.1|27820000000|27821110000|27821110000|5|6"))
	if err != nil {
		t.Fatal(err)
	}
	inv.Body.Close()

	resp, err := http.Post(hs.URL+"/bye", "text/plain", strings.NewReader("BYE ci-retry"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if f.stopCalls != 1 {
		t.Fatalf("want one stop attempt, got %d", f.stopCalls)
	}
	e, ok := st.get("ci-retry")
	if !ok {
		t.Fatal("pending stop entry was dropped")
	}
	if e.switchingID != "sw-retry" || e.hEntry != "5" || e.hID != "6" {
		t.Fatalf("pending entry lost coordinates: %+v", e)
	}
}

func TestMarkStopFailedDoesNotMarkReplacedCall(t *testing.T) {
	st := newStore()
	st.put("ci", entry{switchingID: "old"})
	st.put("ci", entry{switchingID: "new"})
	st.markStopFailed("ci", "old")
	e, ok := st.get("ci")
	if !ok {
		t.Fatal("replacement entry was removed")
	}
	if e.stopFailed {
		t.Fatalf("replacement entry was marked: %+v", e)
	}
}

func TestByeStopAlreadyAbsentRemovesEntry(t *testing.T) {
	f := &fakeFacade{
		startRes:          startResp{Allowed: true, CallID: "sw-absent", TargetURI: "sip:gw:5060", MaxSeconds: 300},
		stopAlreadyAbsent: true,
	}
	hs, st := newTestSipedge(t, f)

	inv, err := http.Post(hs.URL+"/invite", "text/plain",
		strings.NewReader("ci-absent|172.28.0.1|27820000000|27821110000|27821110000|1|2"))
	if err != nil {
		t.Fatal(err)
	}
	inv.Body.Close()

	resp, err := http.Post(hs.URL+"/bye", "text/plain", strings.NewReader("BYE ci-absent"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if _, ok := st.get("ci-absent"); ok {
		t.Fatal("entry kept when switching reported call already absent")
	}
}

func TestInviteAllowReturnsLifetimeAndTarget(t *testing.T) {
	f := &fakeFacade{startRes: startResp{
		Allowed: true, CallID: "sw-lifetime", TargetURI: "sip:gw:5060", MaxSeconds: 305,
	}}
	hs, _ := newTestSipedge(t, f)

	resp, err := http.Post(hs.URL+"/invite", "text/plain",
		strings.NewReader("ci-lifetime|172.28.0.1|27820000000|27821110000|27821110000|1|2"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(body), "305|sip:gw:5060"; got != want {
		t.Fatalf("want %q, got %q", want, got)
	}
}

func TestInviteReplaysDecisionWithoutRestartingCall(t *testing.T) {
	f := &fakeFacade{startRes: startResp{
		Allowed: true, CallID: "sw-replay", TargetURI: "sip:gw:5060", MaxSeconds: 120,
	}}
	hs, _ := newTestSipedge(t, f)
	invite := "ci-replay|172.28.0.1|27820000000|27821110000|27821110000|1|2"

	bodies := make([]string, 0, 2)
	for range 2 {
		resp, err := http.Post(hs.URL+"/invite", "text/plain", strings.NewReader(invite))
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, string(b))
	}
	if f.starts != 1 {
		t.Fatalf("want one facade start, got %d", f.starts)
	}
	if bodies[0] != bodies[1] {
		t.Fatalf("replay body differs: %q != %q", bodies[0], bodies[1])
	}
}

func TestConcurrentInviteReplayStartsOnce(t *testing.T) {
	f := &gatedFacade{
		entered:  make(chan struct{}),
		startRes: startResp{Allowed: true, CallID: "sw-concurrent", TargetURI: "sip:gw:5060", MaxSeconds: 300},
	}
	hs, _ := newTestSipedge(t, f)
	invite := "ci-concurrent|172.28.0.1|27820000000|27821110000|27821110000|1|2"

	type result struct {
		status int
		body   string
	}
	const n = 20
	results := make(chan result, n)
	for range n {
		go func() {
			resp, err := http.Post(hs.URL+"/invite", "text/plain", strings.NewReader(invite))
			if err != nil {
				results <- result{status: -1, body: err.Error()}
				return
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			results <- result{status: resp.StatusCode, body: string(b)}
		}()
	}

	<-f.entered

	var first result
	for i := range n {
		r := <-results
		if i == 0 {
			first = r
			continue
		}
		if r != first {
			t.Errorf("replay %d differs: %+v != %+v", i, r, first)
		}
	}
	if got := f.starts.Load(); got != 1 {
		t.Fatalf("want exactly one facade start, got %d", got)
	}
	if first.status != http.StatusOK || first.body != "300|sip:gw:5060" {
		t.Fatalf("unexpected decision: %+v", first)
	}
}

func TestInviteDenyBodyIsSanitized(t *testing.T) {
	f := &fakeFacade{startRes: startResp{Allowed: false, Reason: "no_route\r\nX-Evil: 1"}}
	hs, _ := newTestSipedge(t, f)

	resp, err := http.Post(hs.URL+"/invite", "text/plain",
		strings.NewReader("ci-sanitize|172.28.0.1|27820000000|27821110000|27821110000|1|2"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "\r") || strings.Contains(string(body), "X-Evil") {
		t.Fatalf("unsafe deny body: %q", body)
	}
	if got, want := string(body), "policy_denied"; got != want {
		t.Fatalf("want %q, got %q", want, got)
	}
}

func TestInviteResponseHasRequestID(t *testing.T) {
	f := &fakeFacade{startRes: startResp{Allowed: true, CallID: "sw-rid", TargetURI: "sip:gw:5060", MaxSeconds: 60}}
	hs, _ := newTestSipedge(t, f)

	resp, err := http.Post(hs.URL+"/invite", "text/plain",
		strings.NewReader("ci-rid|172.28.0.1|27820000000|27821110000|27821110000|1|2"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("x-request-id") == "" {
		t.Fatal("missing request id header")
	}
}

func TestDecisionCacheEvictsOldestWhenFull(t *testing.T) {
	c := newDecisionCache()
	d := decision{status: http.StatusOK, body: "ok"}
	for i := range maxDecisions {
		c.put(fmt.Sprintf("ci-%04d", i), d)
	}
	c.put("ci-new", d)

	if len(c.items) != maxDecisions {
		t.Fatalf("want %d cached decisions, got %d", maxDecisions, len(c.items))
	}
	if _, ok := c.items["ci-0000"]; ok {
		t.Fatal("oldest decision was not evicted")
	}
	if _, ok := c.items["ci-new"]; !ok {
		t.Fatal("new decision is missing")
	}
}

func postText(t *testing.T, url, body string) *http.Response {
	t.Helper()
	resp, err := http.Post(url, "text/plain", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func inviteTracked(t *testing.T, hs *httptest.Server, ci string) {
	t.Helper()
	resp := postText(t, hs.URL+"/invite", ci+"|172.28.0.1|27820000000|27821110000|27821110000|7|9")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("invite %s: want 200, got %d", ci, resp.StatusCode)
	}
}

func TestAnswerCallbackRecordsAnswer(t *testing.T) {
	f := &fakeFacade{
		startRes:       startResp{Allowed: true, CallID: "sw-ans", TargetURI: "sip:gw:5060", MaxSeconds: 300},
		answerAnswered: true,
	}
	hs, st := newTestSipedge(t, f)
	inviteTracked(t, hs, "ci-ans")

	before := time.Now().UnixMilli()
	resp := postText(t, hs.URL+"/answer", "ci-ans")
	resp.Body.Close()
	after := time.Now().UnixMilli()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("want 200, got %d", resp.StatusCode)
	}
	if f.answerCalls != 1 {
		t.Fatalf("want one answer call, got %d", f.answerCalls)
	}
	if len(f.answeredAt) != 1 || f.answeredAt[0] < before || f.answeredAt[0] > after {
		t.Fatalf("answer timestamp %v outside receive window [%d,%d]", f.answeredAt, before, after)
	}
	e, ok := st.get("ci-ans")
	if !ok || !e.answered || e.answerUnknown {
		t.Fatalf("answer not recorded: %+v (tracked=%t)", e, ok)
	}
}

func TestAnswerReplayIsIdempotent(t *testing.T) {
	f := &fakeFacade{
		startRes:       startResp{Allowed: true, CallID: "sw-replay", TargetURI: "sip:gw:5060", MaxSeconds: 300},
		answerAnswered: true,
	}
	hs, st := newTestSipedge(t, f)
	inviteTracked(t, hs, "ci-answer-replay")

	for range 2 {
		resp := postText(t, hs.URL+"/answer", "ci-answer-replay")
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("want 200, got %d", resp.StatusCode)
		}
	}
	if f.answerCalls != 1 {
		t.Fatalf("duplicate answer callback must not re-call switching, got %d", f.answerCalls)
	}
	e, _ := st.get("ci-answer-replay")
	if !e.answered {
		t.Fatalf("answer replay cleared the recorded answer: %+v", e)
	}
}

func TestAnswerCallbackOutageLeavesUnknown(t *testing.T) {
	f := &fakeFacade{
		startRes:  startResp{Allowed: true, CallID: "sw-outage", TargetURI: "sip:gw:5060", MaxSeconds: 300},
		answerErr: errors.New("switching down"),
	}
	hs, st := newTestSipedge(t, f)
	inviteTracked(t, hs, "ci-outage")

	resp := postText(t, hs.URL+"/answer", "ci-outage")
	resp.Body.Close()
	e, ok := st.get("ci-outage")
	if !ok || e.answered || !e.answerUnknown {
		t.Fatalf("answer outage must leave answer_unknown: %+v (tracked=%t)", e, ok)
	}

	resp = postText(t, hs.URL+"/bye", "BYE ci-outage")
	resp.Body.Close()
	if len(f.stopOutcomes) != 1 || f.stopOutcomes[0] != (stopOutcome{Reason: "normal", AnswerState: "unknown"}) {
		t.Fatalf("BYE after answer outage must stop unknown, got %+v", f.stopOutcomes)
	}
}

func TestByeWithoutAnswerStopsUnknown(t *testing.T) {
	f := &fakeFacade{startRes: startResp{Allowed: true, CallID: "sw-unanswered", TargetURI: "sip:gw:5060", MaxSeconds: 300}}
	hs, _ := newTestSipedge(t, f)
	inviteTracked(t, hs, "ci-no-answer")

	resp := postText(t, hs.URL+"/bye", "BYE ci-no-answer")
	resp.Body.Close()
	if len(f.stopOutcomes) != 1 || f.stopOutcomes[0] != (stopOutcome{Reason: "normal", AnswerState: "unknown"}) {
		t.Fatalf("want normal/unknown, got %+v", f.stopOutcomes)
	}
}

func TestAnswerOutageThenCancelStaysUnknown(t *testing.T) {
	f := &fakeFacade{
		startRes:  startResp{Allowed: true, CallID: "sw-out-cancel", TargetURI: "sip:gw:5060", MaxSeconds: 300},
		answerErr: errors.New("switching down"),
	}
	hs, _ := newTestSipedge(t, f)
	inviteTracked(t, hs, "ci-out-cancel")
	postText(t, hs.URL+"/answer", "ci-out-cancel").Body.Close()

	resp := postText(t, hs.URL+"/bye", "CANCEL ci-out-cancel")
	resp.Body.Close()
	want := stopOutcome{Reason: "cancelled", AnswerState: "unknown"}
	if len(f.stopOutcomes) != 1 || f.stopOutcomes[0] != want {
		t.Fatalf("want %+v after answer outage, got %+v", want, f.stopOutcomes)
	}
}

func TestAnswerOutageThenFailureStaysUnknown(t *testing.T) {
	f := &fakeFacade{
		startRes:  startResp{Allowed: true, CallID: "sw-out-fail", TargetURI: "sip:gw:5060", MaxSeconds: 300},
		answerErr: errors.New("switching down"),
	}
	hs, _ := newTestSipedge(t, f)
	inviteTracked(t, hs, "ci-out-fail")
	postText(t, hs.URL+"/answer", "ci-out-fail").Body.Close()

	resp := postText(t, hs.URL+"/failure", "ci-out-fail|486")
	resp.Body.Close()
	want := stopOutcome{Reason: "busy", AnswerState: "unknown"}
	if len(f.stopOutcomes) != 1 || f.stopOutcomes[0] != want {
		t.Fatalf("want %+v after answer outage, got %+v", want, f.stopOutcomes)
	}
}

func TestFailureAfterConfirmedAnswerKeepsAnswered(t *testing.T) {
	f := &fakeFacade{
		startRes:       startResp{Allowed: true, CallID: "sw-ans-fail", TargetURI: "sip:gw:5060", MaxSeconds: 300},
		answerAnswered: true,
		stopErr:        errors.New("switching down"),
	}
	hs, st := newTestSipedge(t, f)
	inviteTracked(t, hs, "ci-ans-fail")
	postText(t, hs.URL+"/answer", "ci-ans-fail").Body.Close()

	resp := postText(t, hs.URL+"/failure", "ci-ans-fail|486")
	resp.Body.Close()
	want := stopOutcome{Reason: "busy", AnswerState: "unanswered"}
	if len(f.stopOutcomes) != 1 || f.stopOutcomes[0] != want {
		t.Fatalf("want normal failure mapping %+v, got %+v", want, f.stopOutcomes)
	}
	e, ok := st.get("ci-ans-fail")
	if !ok || !e.answered || e.answerUnknown {
		t.Fatalf("confirmed answer was lost after failure callback: %+v (tracked=%t)", e, ok)
	}
}

func TestByeAfterAnswerStopsAnswered(t *testing.T) {
	f := &fakeFacade{
		startRes:       startResp{Allowed: true, CallID: "sw-answered", TargetURI: "sip:gw:5060", MaxSeconds: 300},
		answerAnswered: true,
	}
	hs, _ := newTestSipedge(t, f)
	inviteTracked(t, hs, "ci-answered")
	postText(t, hs.URL+"/answer", "ci-answered").Body.Close()

	resp := postText(t, hs.URL+"/bye", "BYE ci-answered")
	resp.Body.Close()
	if len(f.stopOutcomes) != 1 || f.stopOutcomes[0] != (stopOutcome{Reason: "normal", AnswerState: "answered"}) {
		t.Fatalf("want normal/answered, got %+v", f.stopOutcomes)
	}
}

func TestCancelMapsCancelledUnanswered(t *testing.T) {
	f := &fakeFacade{startRes: startResp{Allowed: true, CallID: "sw-cancel2", TargetURI: "sip:gw:5060", MaxSeconds: 300}}
	hs, st := newTestSipedge(t, f)
	inviteTracked(t, hs, "ci-cancel2")

	resp := postText(t, hs.URL+"/bye", "CANCEL ci-cancel2")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("want 200, got %d", resp.StatusCode)
	}
	if len(f.stopOutcomes) != 1 || f.stopOutcomes[0] != (stopOutcome{Reason: "cancelled", AnswerState: "unanswered"}) {
		t.Fatalf("want cancelled/unanswered, got %+v", f.stopOutcomes)
	}
	if _, ok := st.get("ci-cancel2"); ok {
		t.Fatal("cancelled call still tracked")
	}

	// A late INVITE with the same Call-ID stays denied.
	resp = postText(t, hs.URL+"/invite", "ci-cancel2|172.28.0.1|27820000000|27821110000|27821110000|1|2")
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("late invite after CANCEL: want 403, got %d", resp.StatusCode)
	}
}

func TestFailureCallbackMapsStatus(t *testing.T) {
	cases := []struct {
		status int
		reason string
	}{
		{486, "busy"},
		{408, "no_answer"},
		{480, "no_answer"},
		{487, "failed"},
		{503, "failed"},
		{603, "failed"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%d", tc.status), func(t *testing.T) {
			sw := fmt.Sprintf("sw-fail-%d", tc.status)
			ci := fmt.Sprintf("ci-fail-%d", tc.status)
			f := &fakeFacade{startRes: startResp{Allowed: true, CallID: sw, TargetURI: "sip:gw:5060", MaxSeconds: 300}}
			hs, st := newTestSipedge(t, f)
			inviteTracked(t, hs, ci)

			resp := postText(t, hs.URL+"/failure", fmt.Sprintf("%s|%d", ci, tc.status))
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("want 200, got %d", resp.StatusCode)
			}
			want := stopOutcome{Reason: tc.reason, AnswerState: "unanswered"}
			if len(f.stopOutcomes) != 1 || f.stopOutcomes[0] != want {
				t.Fatalf("want %+v, got %+v", want, f.stopOutcomes)
			}
			if _, ok := st.get(ci); ok {
				t.Fatal("failed call still tracked after stop")
			}
		})
	}
}

func TestDuplicateStopKeepsFirstOutcome(t *testing.T) {
	f := &fakeFacade{
		startRes: startResp{Allowed: true, CallID: "sw-dup", TargetURI: "sip:gw:5060", MaxSeconds: 300},
		stopErr:  errors.New("switching down"),
	}
	hs, st := newTestSipedge(t, f)
	inviteTracked(t, hs, "ci-dup")

	postText(t, hs.URL+"/failure", "ci-dup|486").Body.Close()
	// Duplicate failure and a following BYE must not replace or re-attempt the stop.
	postText(t, hs.URL+"/failure", "ci-dup|408").Body.Close()
	postText(t, hs.URL+"/bye", "BYE ci-dup").Body.Close()

	if f.stopCalls != 1 {
		t.Fatalf("duplicate callbacks re-attempted stop: %d calls, outcomes %+v", f.stopCalls, f.stopOutcomes)
	}
	want := stopOutcome{Reason: "busy", AnswerState: "unanswered"}
	if f.stopOutcomes[0] != want {
		t.Fatalf("want first outcome %+v, got %+v", want, f.stopOutcomes)
	}
	e, ok := st.get("ci-dup")
	if !ok || !e.stopFailed || e.stop == nil || *e.stop != want {
		t.Fatalf("stored stop metadata lost: %+v (tracked=%t)", e, ok)
	}
}

func TestCallbackBadBodies(t *testing.T) {
	f := &fakeFacade{startRes: startResp{Allowed: true, CallID: "sw-bad", TargetURI: "sip:gw:5060", MaxSeconds: 300}}
	hs, _ := newTestSipedge(t, f)
	inviteTracked(t, hs, "ci-bad")

	for _, tc := range []struct{ path, body string }{
		{"/answer", ""},
		{"/failure", "ci-bad"},
		{"/failure", "ci-bad|abc"},
		{"/failure", "ci-bad|999"},
		{"/bye", ""},
		{"/bye", "BYE"},
		{"/bye", "CANCEL"},
	} {
		resp := postText(t, hs.URL+tc.path, tc.body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s %q: want 400, got %d", tc.path, tc.body, resp.StatusCode)
		}
	}
}

func TestBeginStopKeepsFirstOutcome(t *testing.T) {
	st := newStore()
	st.put("ci", entry{switchingID: "sw"})
	first := stopOutcome{Reason: "busy", AnswerState: "unanswered"}
	if got, ok := st.beginStop("ci", "sw", first); !ok || got != first {
		t.Fatalf("first beginStop = (%+v,%t), want (%+v,true)", got, ok, first)
	}
	second := stopOutcome{Reason: "normal", AnswerState: "unknown"}
	if got, ok := st.beginStop("ci", "sw", second); ok || got != first {
		t.Fatalf("second beginStop = (%+v,%t), want first outcome and no attempt", got, ok)
	}
	if got, ok := st.beginStop("ci", "other", second); ok {
		t.Fatalf("stale switching id claimed stop: %+v", got)
	}
}
