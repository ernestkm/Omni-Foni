package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	mediationpb "omnifoni/mediation/gen/mediationpb"
	pb "omnifoni/switching/gen/switchingpb"
)

func facadeTestServer(t *testing.T, reg *Registry) (*httptest.Server, *grpc.ClientConn) {
	t.Helper()
	cc, err := grpc.NewClient(chargingAddr(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cc.Close() })
	srv := httptest.NewServer(newFacade(reg, cc))
	t.Cleanup(srv.Close)
	return srv, cc
}

func TestFacadeStartAllowsAndReturnsTarget(t *testing.T) {
	seed(t, "acc-facade", 100000, "2782", "0.010000")
	reg := NewRegistry().WithRouting(fixedResolver{"trunk-a", "sip:gw:5060"})
	srv, _ := facadeTestServer(t, reg)

	resp, err := http.Post(srv.URL+"/start", "application/json",
		strings.NewReader(`{"account_id":"acc-facade","destination":"27821110000","cli":"27820000000"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out startResp
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if !out.Allowed || out.TargetURI != "sip:gw:5060" || out.CallID == "" {
		t.Fatalf("unexpected start response: %+v", out)
	}

	// stop it
	stopResp, err := http.Post(srv.URL+"/stop", "application/json",
		strings.NewReader(`{"call_id":"`+out.CallID+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	stopResp.Body.Close()
}

func TestFacadeStartNoRouteDenies(t *testing.T) {
	reg := NewRegistry().WithRouting(fixedResolver{"", ""})
	srv, _ := facadeTestServer(t, reg)

	resp, err := http.Post(srv.URL+"/start", "application/json",
		strings.NewReader(`{"account_id":"acc-x","destination":"27821110000"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out startResp
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Allowed || out.Reason != "no_route" {
		t.Fatalf("want no_route denial, got %+v", out)
	}
}

func TestFacadeStartBadInput(t *testing.T) {
	srv, _ := facadeTestServer(t, NewRegistry())
	resp, err := http.Post(srv.URL+"/start", "application/json", strings.NewReader(`{"cli":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("want 400, got %d", resp.StatusCode)
	}
}

func TestFacadeStartReturnsTrunkID(t *testing.T) {
	seed(t, "acc-trunk-http", 100000, "2782", "0.010000")
	reg := NewRegistry().WithRouting(fixedResolver{"trunk-a", "sip:gw:5060"})
	srv, _ := facadeTestServer(t, reg)

	resp, err := http.Post(srv.URL+"/start", "application/json",
		strings.NewReader(`{"account_id":"acc-trunk-http","destination":"27821110000","cli":"27820000000"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Allowed bool   `json:"allowed"`
		CallID  string `json:"call_id"`
		TrunkID string `json:"trunk_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if !out.Allowed || out.TrunkID != "trunk-a" {
		t.Fatalf("unexpected start response: %+v", out)
	}
	_, _ = http.Post(srv.URL+"/stop", "application/json",
		strings.NewReader(`{"call_id":"`+out.CallID+`"}`))
}

func TestFacadeResponseHasRequestID(t *testing.T) {
	srv, _ := facadeTestServer(t, NewRegistry())
	resp, err := http.Post(srv.URL+"/start", "application/json", strings.NewReader(`{"cli":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("x-request-id") == "" {
		t.Fatal("missing request id header")
	}
}

func TestFacadeLiveListsCalls(t *testing.T) {
	seed(t, "acc-live-facade", 100000, "2782", "0.010000")
	reg := NewRegistry().WithRouting(fixedResolver{"trunk-a", "sip:gw:5060"})
	srv, _ := facadeTestServer(t, reg)

	startHTTPResp, err := http.Post(srv.URL+"/start", "application/json",
		strings.NewReader(`{"account_id":"acc-live-facade","destination":"27821110000"}`))
	if err != nil {
		t.Fatal(err)
	}
	var sr startResp
	_ = json.NewDecoder(startHTTPResp.Body).Decode(&sr)
	startHTTPResp.Body.Close()

	live, err := http.Get(srv.URL + "/live")
	if err != nil {
		t.Fatal(err)
	}
	defer live.Body.Close()
	var lr struct {
		Calls []struct {
			CallID string `json:"call_id"`
		} `json:"calls"`
	}
	if err := json.NewDecoder(live.Body).Decode(&lr); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range lr.Calls {
		if c.CallID == sr.CallID {
			found = true
		}
	}
	if !found {
		t.Fatalf("live call %s not listed", sr.CallID)
	}

	// cleanup
	_, _ = http.Post(srv.URL+"/stop", "application/json",
		strings.NewReader(`{"call_id":"`+sr.CallID+`"}`))
}

// answerTimestamp returns a millisecond timestamp guaranteed to be after a
// just-started call: the call start is nanosecond-precision while the wire
// timestamp is truncated to milliseconds.
func answerTimestamp() int64 {
	time.Sleep(2 * time.Millisecond)
	return time.Now().UnixMilli()
}

// postJSON posts a JSON body and returns the response with its body read.
func postJSON(t *testing.T, url, body string) (*http.Response, []byte) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, b
}

func startCallHTTP(t *testing.T, srv *httptest.Server, account, dest string) startResp {
	t.Helper()
	resp, body := postJSON(t, srv.URL+"/start", fmt.Sprintf(
		`{"account_id":%q,"destination":%q}`, account, dest))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("start status %d: %s", resp.StatusCode, body)
	}
	var out startResp
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if !out.Allowed {
		t.Fatalf("start denied: %+v", out)
	}
	return out
}

// waitForCDR blocks until the recording publisher has one CDR.
func waitForCDR(t *testing.T, pub *terminalCDRs) *mediationpb.CallCdr {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if rows := pub.snapshot(); len(rows) > 0 {
			return rows[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("CDR never published")
	return nil
}

func TestFacadeAnswerTruthTable(t *testing.T) {
	seed(t, "acc-answer-http", 100000, "2782", "0.010000")
	pub := &terminalCDRs{}
	reg := NewRegistryWithCDRs(pub).WithRouting(fixedResolver{"trunk-a", "sip:gw:5060"})
	srv, _ := facadeTestServer(t, reg)
	sr := startCallHTTP(t, srv, "acc-answer-http", "27821110000")
	at := answerTimestamp()

	resp, body := postJSON(t, srv.URL+"/answer",
		fmt.Sprintf(`{"call_id":%q,"answered_at_ms":%d}`, sr.CallID, at))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first answer status %d: %s", resp.StatusCode, body)
	}
	var first struct {
		Answered        bool `json:"answered"`
		AlreadyAnswered bool `json:"already_answered"`
	}
	if err := json.Unmarshal(body, &first); err != nil {
		t.Fatal(err)
	}
	if !first.Answered || first.AlreadyAnswered {
		t.Fatalf("first answer = %+v, want true,false", first)
	}

	// A replay with a different timestamp keeps the first answer.
	resp, body = postJSON(t, srv.URL+"/answer",
		fmt.Sprintf(`{"call_id":%q,"answered_at_ms":%d}`, sr.CallID, at+1000))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("replay status %d: %s", resp.StatusCode, body)
	}
	var replay struct {
		Answered        bool `json:"answered"`
		AlreadyAnswered bool `json:"already_answered"`
	}
	if err := json.Unmarshal(body, &replay); err != nil {
		t.Fatal(err)
	}
	if !replay.Answered || !replay.AlreadyAnswered {
		t.Fatalf("replay = %+v, want true,true", replay)
	}

	resp, body = postJSON(t, srv.URL+"/stop", fmt.Sprintf(`{"call_id":%q}`, sr.CallID))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stop status %d: %s", resp.StatusCode, body)
	}
	resp, body = postJSON(t, srv.URL+"/answer",
		fmt.Sprintf(`{"call_id":%q,"answered_at_ms":%d}`, sr.CallID, at+2000))
	var postStop struct {
		Answered        bool `json:"answered"`
		AlreadyAnswered bool `json:"already_answered"`
	}
	if err := json.Unmarshal(body, &postStop); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || postStop.Answered || !postStop.AlreadyAnswered {
		t.Fatalf("post-stop answer = %d %+v, want 200 false,true", resp.StatusCode, postStop)
	}
	if got := waitForCDR(t, pub); got.GetAnswerState() != mediationpb.AnswerState_ANSWERED || got.GetAnsweredAtMs() != at {
		t.Fatalf("post-stop answer changed CDR: %+v", got)
	}
}

func TestFacadeAnswerInvalidInput(t *testing.T) {
	seed(t, "acc-answer-bad", 100000, "2782", "0.010000")
	reg := NewRegistry().WithRouting(fixedResolver{"trunk-a", "sip:gw:5060"})
	srv, _ := facadeTestServer(t, reg)
	sr := startCallHTTP(t, srv, "acc-answer-bad", "27821110000")

	for _, tc := range []struct{ name, body string }{
		{"before start", fmt.Sprintf(`{"call_id":%q,"answered_at_ms":1}`, sr.CallID)},
		{"negative", fmt.Sprintf(`{"call_id":%q,"answered_at_ms":-1}`, sr.CallID)},
		{"missing call id", `{"answered_at_ms":1}`},
		{"malformed", `{`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := postJSON(t, srv.URL+"/answer", tc.body)
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status %d, want 400: %s", resp.StatusCode, body)
			}
		})
	}

	resp, body := postJSON(t, srv.URL+"/answer", `{"call_id":"missing","answered_at_ms":0}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unknown answer status %d: %s", resp.StatusCode, body)
	}
	var out struct {
		Answered        bool `json:"answered"`
		AlreadyAnswered bool `json:"already_answered"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if out.Answered || out.AlreadyAnswered {
		t.Fatalf("unknown answer = %+v, want false,false", out)
	}
	_, _ = postJSON(t, srv.URL+"/stop", fmt.Sprintf(`{"call_id":%q}`, sr.CallID))
}

func TestFacadeStopOutcomeCarriesTerminalMetadata(t *testing.T) {
	seed(t, "acc-stop-outcome", 100000, "2782", "0.010000")
	pub := &terminalCDRs{}
	reg := NewRegistryWithCDRs(pub).WithRouting(fixedResolver{"trunk-a", "sip:gw:5060"})
	srv, _ := facadeTestServer(t, reg)
	sr := startCallHTTP(t, srv, "acc-stop-outcome", "27821110000")
	at := answerTimestamp()
	if resp, body := postJSON(t, srv.URL+"/answer",
		fmt.Sprintf(`{"call_id":%q,"answered_at_ms":%d}`, sr.CallID, at)); resp.StatusCode != http.StatusOK {
		t.Fatalf("answer status %d: %s", resp.StatusCode, body)
	}

	// answer_state unknown must not downgrade the confirmed answer.
	resp, body := postJSON(t, srv.URL+"/stop",
		fmt.Sprintf(`{"call_id":%q,"reason":"busy","answer_state":"unknown"}`, sr.CallID))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stop status %d: %s", resp.StatusCode, body)
	}
	var out struct {
		Stopped bool `json:"stopped"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if !out.Stopped {
		t.Fatalf("stop = %+v, want stopped", out)
	}
	got := waitForCDR(t, pub)
	if got.GetEndReason() != "busy" || got.GetAnswerState() != mediationpb.AnswerState_ANSWERED ||
		got.GetAnsweredAtMs() != at {
		t.Fatalf("CDR lost terminal metadata: %+v", got)
	}
}

func TestFacadeStopUnansweredOutcome(t *testing.T) {
	seed(t, "acc-stop-unanswered", 100000, "2782", "0.010000")
	pub := &terminalCDRs{}
	reg := NewRegistryWithCDRs(pub).WithRouting(fixedResolver{"trunk-a", "sip:gw:5060"})
	srv, _ := facadeTestServer(t, reg)
	sr := startCallHTTP(t, srv, "acc-stop-unanswered", "27821110000")

	resp, body := postJSON(t, srv.URL+"/stop",
		fmt.Sprintf(`{"call_id":%q,"reason":"no_answer","answer_state":"unanswered"}`, sr.CallID))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stop status %d: %s", resp.StatusCode, body)
	}
	got := waitForCDR(t, pub)
	if got.GetEndReason() != "no_answer" || got.GetAnswerState() != mediationpb.AnswerState_UNANSWERED ||
		got.GetAnsweredAtMs() != 0 {
		t.Fatalf("unanswered CDR = %+v", got)
	}
}

func TestFacadeStopInvalidOutcome(t *testing.T) {
	srv, _ := facadeTestServer(t, NewRegistry())
	for _, tc := range []struct{ name, body string }{
		{"bad reason", `{"call_id":"missing","reason":"bogus"}`},
		{"bad state", `{"call_id":"missing","answer_state":"answered-ish"}`},
		{"numeric state", `{"call_id":"missing","answer_state":"9"}`},
		{"missing call id", `{"reason":"normal"}`},
		{"malformed", `{`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := postJSON(t, srv.URL+"/stop", tc.body)
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status %d, want 400: %s", resp.StatusCode, body)
			}
		})
	}

	// Empty reason/state remains compatible and reports the unknown call.
	resp, body := postJSON(t, srv.URL+"/stop", `{"call_id":"missing"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("empty stop status %d: %s", resp.StatusCode, body)
	}
}

func TestGRPCAnswerTruthTable(t *testing.T) {
	seed(t, "acc-answer-grpc", 100000, "2782", "0.010000")
	pub := &terminalCDRs{}
	client := startSwitchingWithCDR(t, chargingAddr(), pub)
	sw := pb.NewSwitchingClient(client)
	res, err := sw.StartCall(context.Background(), &pb.StartCallRequest{
		AccountId: "acc-answer-grpc", Destination: "27821110000"})
	if err != nil || !res.GetAllowed() {
		t.Fatalf("start = (%+v, %v)", res, err)
	}
	at := answerTimestamp()

	first, err := sw.AnswerCall(context.Background(), &pb.AnswerCallRequest{
		CallId: res.GetCallId(), AnsweredAtMs: at})
	if err != nil || !first.GetAnswered() || first.GetAlreadyAnswered() {
		t.Fatalf("first answer = (%+v, %v), want true,false", first, err)
	}
	replay, err := sw.AnswerCall(context.Background(), &pb.AnswerCallRequest{
		CallId: res.GetCallId(), AnsweredAtMs: at + 1000})
	if err != nil || !replay.GetAnswered() || !replay.GetAlreadyAnswered() {
		t.Fatalf("replay = (%+v, %v), want true,true", replay, err)
	}

	if _, err := sw.StopCall(context.Background(), &pb.StopCallRequest{CallId: res.GetCallId()}); err != nil {
		t.Fatal(err)
	}
	postStop, err := sw.AnswerCall(context.Background(), &pb.AnswerCallRequest{
		CallId: res.GetCallId(), AnsweredAtMs: at + 2000})
	if err != nil || postStop.GetAnswered() || !postStop.GetAlreadyAnswered() {
		t.Fatalf("post-stop answer = (%+v, %v), want false,true", postStop, err)
	}
	got := waitForCDR(t, pub)
	if got.GetAnswerState() != mediationpb.AnswerState_ANSWERED || got.GetAnsweredAtMs() != at {
		t.Fatalf("post-stop answer changed CDR: %+v", got)
	}
}

func TestGRPCAnswerInvalidTimestamp(t *testing.T) {
	seed(t, "acc-answer-grpc-bad", 100000, "2782", "0.010000")
	client := startSwitchingWithCDR(t, chargingAddr(), nil)
	sw := pb.NewSwitchingClient(client)
	res, err := sw.StartCall(context.Background(), &pb.StartCallRequest{
		AccountId: "acc-answer-grpc-bad", Destination: "27821110000"})
	if err != nil || !res.GetAllowed() {
		t.Fatalf("start = (%+v, %v)", res, err)
	}

	for _, ms := range []int64{1, -1} {
		_, err := sw.AnswerCall(context.Background(), &pb.AnswerCallRequest{
			CallId: res.GetCallId(), AnsweredAtMs: ms})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("answered_at_ms %d: code %v, want InvalidArgument (%v)", ms, status.Code(err), err)
		}
	}
	unknown, err := sw.AnswerCall(context.Background(), &pb.AnswerCallRequest{CallId: "missing"})
	if err != nil || unknown.GetAnswered() || unknown.GetAlreadyAnswered() {
		t.Fatalf("unknown answer = (%+v, %v), want false,false", unknown, err)
	}
	_, _ = sw.StopCall(context.Background(), &pb.StopCallRequest{CallId: res.GetCallId()})
}

func TestGRPCStopOutcomeAndValidation(t *testing.T) {
	seed(t, "acc-stop-grpc", 100000, "2782", "0.010000")
	pub := &terminalCDRs{}
	client := startSwitchingWithCDR(t, chargingAddr(), pub)
	sw := pb.NewSwitchingClient(client)
	res, err := sw.StartCall(context.Background(), &pb.StartCallRequest{
		AccountId: "acc-stop-grpc", Destination: "27821110000"})
	if err != nil || !res.GetAllowed() {
		t.Fatalf("start = (%+v, %v)", res, err)
	}
	at := answerTimestamp()
	if _, err := sw.AnswerCall(context.Background(), &pb.AnswerCallRequest{
		CallId: res.GetCallId(), AnsweredAtMs: at}); err != nil {
		t.Fatal(err)
	}
	stop, err := sw.StopCall(context.Background(), &pb.StopCallRequest{
		CallId: res.GetCallId(), Reason: "cancelled", AnswerState: pb.AnswerState_UNANSWERED})
	if err != nil || !stop.GetStopped() {
		t.Fatalf("stop = (%+v, %v)", stop, err)
	}
	got := waitForCDR(t, pub)
	if got.GetEndReason() != "cancelled" || got.GetAnswerState() != mediationpb.AnswerState_ANSWERED ||
		got.GetAnsweredAtMs() != at {
		t.Fatalf("CDR lost terminal metadata: %+v", got)
	}

	for _, tc := range []struct {
		name string
		req  *pb.StopCallRequest
	}{
		{"bad reason", &pb.StopCallRequest{CallId: "missing", Reason: "bogus"}},
		{"bad state", &pb.StopCallRequest{CallId: "missing", AnswerState: pb.AnswerState(9)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := sw.StopCall(context.Background(), tc.req); status.Code(err) != codes.InvalidArgument {
				t.Fatalf("code %v, want InvalidArgument (%v)", status.Code(err), err)
			}
		})
	}
}

func TestGRPCStopEmptyCompatibility(t *testing.T) {
	seed(t, "acc-stop-grpc-compat", 100000, "2782", "0.010000")
	pub := &terminalCDRs{}
	client := startSwitchingWithCDR(t, chargingAddr(), pub)
	sw := pb.NewSwitchingClient(client)
	res, err := sw.StartCall(context.Background(), &pb.StartCallRequest{
		AccountId: "acc-stop-grpc-compat", Destination: "27821110000"})
	if err != nil || !res.GetAllowed() {
		t.Fatalf("start = (%+v, %v)", res, err)
	}
	stop, err := sw.StopCall(context.Background(), &pb.StopCallRequest{CallId: res.GetCallId()})
	if err != nil || !stop.GetStopped() {
		t.Fatalf("stop = (%+v, %v)", stop, err)
	}
	got := waitForCDR(t, pub)
	if got.GetEndReason() != "normal" || got.GetAnswerState() != mediationpb.AnswerState_ANSWER_UNKNOWN ||
		got.GetAnsweredAtMs() != 0 {
		t.Fatalf("empty stop compatibility changed: %+v", got)
	}
}
