package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	cataloguepb "omnifoni/catalogue/gen/cataloguepb"
	chargingpb "omnifoni/charging/gen/chargingpb"
	mediationpb "omnifoni/mediation/gen/mediationpb"
	routingpb "omnifoni/routing/gen/routingpb"
	sbcpb "omnifoni/sbc/gen/sbcpb"
	pb "omnifoni/switching/gen/switchingpb"
)

// Integration tests need the dev data layer: charging on :50051 and its
// Postgres DB (make up).
func chargingAddr() string {
	if s := os.Getenv("SWITCHING_CHARGING_ADDR"); s != "" {
		return s
	}
	return "localhost:50051"
}

func chargingDSN() string {
	if s := os.Getenv("CHARGING_DSN"); s != "" {
		return s
	}
	return "postgres://postgres:dev-only@localhost:5432/charging"
}

var (
	charging chargingpb.ChargingClient
	db       *pgxpool.Pool
)

func TestMain(m *testing.M) {
	var err error
	ccc, err := grpc.NewClient(chargingAddr(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		fmt.Fprintln(os.Stderr, "charging client:", err)
		os.Exit(1)
	}
	charging = chargingpb.NewChargingClient(ccc)
	db, err = pgxpool.New(context.Background(), chargingDSN())
	if err != nil {
		fmt.Fprintln(os.Stderr, "db:", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// startSwitching serves an in-process switching server backed by the given
// charging endpoint and returns a client connection to it. pub may be nil.
func startSwitchingWithCDR(t *testing.T, chargingEndpoint string, pub CDRPublisher) *grpc.ClientConn {
	return startSwitchingFull(t, chargingEndpoint, pub, nil)
}

// startSwitchingFull additionally wires a dial-plan resolver when non-nil
// and an SBC checker when non-nil.
func startSwitchingFull(t *testing.T, chargingEndpoint string, pub CDRPublisher, res RouteResolver) *grpc.ClientConn {
	return startSwitchingAll(t, chargingEndpoint, pub, res, nil)
}

func startSwitchingAll(t *testing.T, chargingEndpoint string, pub CDRPublisher, res RouteResolver, sbc SbcChecker) *grpc.ClientConn {
	t.Helper()
	cc, err := grpc.NewClient(chargingEndpoint, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cc.Close() })

	lis := bufconn.Listen(1024 * 1024)
	srv := grpc.NewServer()
	reg := NewRegistryWithCDRs(pub)
	if res != nil {
		reg = reg.WithRouting(res)
	}
	if sbc != nil {
		reg = reg.WithSBC(sbc)
	}
	pb.RegisterSwitchingServer(srv, &switchingServer{reg: reg, cc: cc})
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)

	client, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return client
}

func startSwitching(t *testing.T, chargingEndpoint string) *grpc.ClientConn {
	return startSwitchingWithCDR(t, chargingEndpoint, nil)
}

// seed creates an account and one rate row; dest must start with prefix.
func seed(t *testing.T, account string, balanceMinor int64, prefix, rate string) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.Exec(ctx, `TRUNCATE ledger, sessions`); err != nil {
		t.Fatal(err)
	}
	// Rates live in Catalogue (P1 slice three); seed via its gRPC like the
	// charging tests do. The stale charging.rates table is a decoy.
	if _, err := catalogue(t).PutRate(ctx, &cataloguepb.PutRateRequest{Prefix: prefix, RatePerSec: rate}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx,
		`INSERT INTO accounts (account_id, kind, balance) VALUES ($1, 'prepaid', $2)
		 ON CONFLICT (account_id) DO UPDATE SET balance = $2, kind = 'prepaid', credit_limit = 0`,
		account, balanceMinor); err != nil {
		t.Fatal(err)
	}
}

func catalogue(t *testing.T) cataloguepb.CatalogueClient {
	t.Helper()
	addr := os.Getenv("CATALOGUE_ADDR")
	if addr == "" {
		addr = "localhost:50053"
	}
	cc, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cc.Close() })
	return cataloguepb.NewCatalogueClient(cc)
}

func startCall(t *testing.T, client *grpc.ClientConn, account, dest string) *pb.StartCallResponse {
	t.Helper()
	resp, err := pb.NewSwitchingClient(client).StartCall(context.Background(),
		&pb.StartCallRequest{AccountId: account, Destination: dest})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// collect streams events until the done event appears or the deadline hits.
func collect(t *testing.T, client *grpc.ClientConn, callID string, deadline time.Duration) []*pb.CallEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	stream, err := pb.NewSwitchingClient(client).CallEvents(ctx, &pb.CallEventsRequest{CallId: callID})
	if err != nil {
		t.Fatal(err)
	}
	var evs []*pb.CallEvent
	for {
		ev, err := stream.Recv()
		if err == io.EOF {
			return evs
		}
		if ctx.Err() != nil {
			return evs
		}
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, ev)
		if ev.Type == pb.CallEvent_TERMINATED || ev.Type == pb.CallEvent_RELEASED {
			return evs
		}
	}
}

// TestExhaustionTermination: balance 5 at 1 minor/second; the call must be
// terminated with reason balance_exhausted by the 6s tick, and the charged
// amount must equal the seeded balance exactly.
func TestExhaustionTermination(t *testing.T) {
	seed(t, "acc-exh", 5, "3555", "1.000000")
	client := startSwitching(t, chargingAddr())

	resp := startCall(t, client, "acc-exh", "35551234567")
	if !resp.Allowed {
		t.Fatalf("denied: %+v", resp)
	}

	evs := collect(t, client, resp.CallId, 12*time.Second)
	if len(evs) == 0 || evs[len(evs)-1].Type != pb.CallEvent_TERMINATED {
		t.Fatalf("no termination event: %+v", evs)
	}
	last := evs[len(evs)-1]
	if last.Reason != "balance_exhausted" {
		t.Fatalf("reason %q, want balance_exhausted", last.Reason)
	}
	// Charged seconds = tick count; cost per tick is 1 minor, so the account
	// must be drained to zero, never negative.
	if last.ChargedSeconds < 5 || last.ChargedSeconds > 7 {
		t.Fatalf("charged seconds %d, want 5..7", last.ChargedSeconds)
	}
	var balance int64
	if err := db.QueryRow(context.Background(),
		`SELECT balance FROM accounts WHERE account_id='acc-exh'`).Scan(&balance); err != nil {
		t.Fatal(err)
	}
	if balance != 0 {
		t.Fatalf("balance %d, want 0 (drained, never negative)", balance)
	}
}

// TestFailClosedOnOcsOutage: unreachable OCS denies the call outright.
func TestFailClosedOnOcsOutage(t *testing.T) {
	client := startSwitching(t, "127.0.0.1:1") // nothing listens here
	resp := startCall(t, client, "acc-x", "35551234567")
	if resp.Allowed || resp.Reason != "ocs_unavailable" {
		t.Fatalf("want ocs_unavailable deny, got %+v", resp)
	}
}

// TestStopCallReleases: a stopped call emits RELEASED and the OCS session is
// released (no further charges).
func TestStopCallReleases(t *testing.T) {
	seed(t, "acc-stop", 1000, "3555", "1.000000")
	client := startSwitching(t, chargingAddr())

	resp := startCall(t, client, "acc-stop", "35551234567")
	if !resp.Allowed {
		t.Fatalf("denied: %+v", resp)
	}
	time.Sleep(1500 * time.Millisecond) // let a tick or two run
	stopCall(t, client, resp.CallId)
	waitReleased(t, client, resp.CallId)
	var released bool
	if err := db.QueryRow(context.Background(),
		`SELECT released FROM sessions WHERE session_id = $1`, resp.SessionId).Scan(&released); err != nil {
		t.Fatal(err)
	}
	if !released {
		t.Fatal("session not released in OCS")
	}
}

// TestDeniedCallNotCreated: an OCS deny produces no call and no events stream.
func TestDeniedCallNotCreated(t *testing.T) {
	seed(t, "acc-deny", 0, "3555", "1.000000")
	client := startSwitching(t, chargingAddr())
	resp := startCall(t, client, "acc-deny", "35551234567")
	if resp.Allowed || resp.Reason != "insufficient_balance" {
		t.Fatalf("want insufficient_balance, got %+v", resp)
	}
	if resp.CallId != "" {
		t.Fatalf("no call should be created, got %q", resp.CallId)
	}
}

// routingClientFor connects to the dev routing service for rule seeding and
// as a real resolver implementation.
func routingClientFor(t *testing.T) routingpb.RoutingClient {
	t.Helper()
	addr := os.Getenv("SWITCHING_ROUTING_ADDR")
	if addr == "" {
		addr = "localhost:50057"
	}
	cc, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cc.Close() })
	return routingpb.NewRoutingClient(cc)
}

// seedLcr installs an LCR candidate (and enables its trunk) via routing gRPC.
func seedLcr(t *testing.T, rc routingpb.RoutingClient, prefix, trunk string, cost int64) {
	t.Helper()
	ctx := context.Background()
	if _, err := rc.PutTrunk(ctx, &routingpb.PutTrunkRequest{TrunkId: trunk, Enabled: true, TargetUri: fmt.Sprintf("sip:%s:5060", trunk)}); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.PutLcrRoute(ctx, &routingpb.PutLcrRouteRequest{Prefix: prefix, TrunkId: trunk, CostPerSec: cost}); err != nil {
		t.Fatal(err)
	}
}

// TestRoutedCallAllowed: a cheapest-valid-trunk candidate lets the call through.
func TestRoutedCallAllowed(t *testing.T) {
	seed(t, "acc-route", 1000, "3555", "1.000000")
	rc := routingClientFor(t)
	seedLcr(t, rc, "3555", "trunk-a", 2)
	client := startSwitchingFull(t, chargingAddr(), nil, routingClient{rc})
	resp := startCall(t, client, "acc-route", "35551234567")
	if !resp.Allowed {
		t.Fatalf("denied: %+v", resp)
	}
}

// TestUnroutedDenied: no dial-plan rule denies with no_route, no call created.
func TestUnroutedDenied(t *testing.T) {
	seed(t, "acc-noroute", 1000, "3555", "1.000000")
	rc := routingClientFor(t)
	client := startSwitchingFull(t, chargingAddr(), nil, routingClient{rc})
	resp := startCall(t, client, "acc-noroute", "9988776655")
	if resp.Allowed || resp.Reason != "no_route" {
		t.Fatalf("want no_route deny, got %+v", resp)
	}
	if resp.CallId != "" {
		t.Fatalf("no call should be created, got %q", resp.CallId)
	}
}

// TestRoutingOutageFailClosed: unreachable Routing denies the call outright.
func TestRoutingOutageFailClosed(t *testing.T) {
	seed(t, "acc-routeout", 1000, "3555", "1.000000")
	dead, err := grpc.NewClient("passthrough:///127.0.0.1:1",
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dead.Close() })
	client := startSwitchingFull(t, chargingAddr(), nil, routingClient{routingpb.NewRoutingClient(dead)})
	resp := startCall(t, client, "acc-routeout", "35551234567")
	if resp.Allowed || resp.Reason != "routing_unavailable" {
		t.Fatalf("want routing_unavailable deny, got %+v", resp)
	}
}

type fixedResolver struct{ trunk, target string }

func (f fixedResolver) Resolve(_ context.Context, _ string) (string, string, error) {
	return f.trunk, f.target, nil
}

func TestStartCallReturnsTrunkTarget(t *testing.T) {
	seed(t, "acc-target", 100000, "2782", "0.010000")
	client := startSwitchingAll(t, chargingAddr(), nil, fixedResolver{"trunk-a", "sip:gw:5060"}, nil)
	sc := pb.NewSwitchingClient(client)

	res, err := sc.StartCall(context.Background(), &pb.StartCallRequest{
		AccountId: "acc-target", Destination: "27821110000", Cli: "27820000000",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.GetAllowed() {
		t.Fatalf("call denied: %s", res.GetReason())
	}
	if res.GetTargetUri() != "sip:gw:5060" {
		t.Fatalf("want target sip:gw:5060, got %q", res.GetTargetUri())
	}
	sc.StopCall(context.Background(), &pb.StopCallRequest{CallId: res.GetCallId()})
}

// fakeSbc is an in-process SbcChecker with a concurrent-call limit.
type fakeSbc struct {
	limit         int
	err           error
	mu            sync.Mutex
	active        int
	lastAccountID string
}

func (f *fakeSbc) CheckCall(ctx context.Context, req *sbcpb.CheckCallRequest) (*sbcpb.CheckCallResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastAccountID = req.GetAccountId()
	if f.err != nil {
		return nil, f.err
	}
	if f.active >= f.limit {
		return &sbcpb.CheckCallResponse{Allowed: false, Reason: "trunk_limit_exceeded"}, nil
	}
	f.active++
	return &sbcpb.CheckCallResponse{Allowed: true}, nil
}

func (f *fakeSbc) EndCall(ctx context.Context, req *sbcpb.EndCallRequest) (*sbcpb.EndCallResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active--
	return &sbcpb.EndCallResponse{}, nil
}

// TestSbcLimitEnforced: a second concurrent call on a 1-call trunk is denied
// through the SBC playbook; ending the first call frees the slot.
func TestSbcLimitEnforced(t *testing.T) {
	seed(t, "acc-sbclimit", 1000, "3555", "1.000000")
	rc := routingClientFor(t)
	seedLcr(t, rc, "3555", "trunk-sbcl", 2)
	fsb := &fakeSbc{limit: 1}
	client := startSwitchingAll(t, chargingAddr(), nil,
		routingClient{rc}, fsb)

	first := startCall(t, client, "acc-sbclimit", "35551234567")
	if !first.Allowed {
		t.Fatalf("first call denied: %+v", first)
	}
	second := startCall(t, client, "acc-sbclimit", "35551234567")
	if second.Allowed || second.Reason != "trunk_limit_exceeded" {
		t.Fatalf("want trunk_limit_exceeded deny, got %+v", second)
	}
	stopCall(t, client, first.CallId)
	waitReleased(t, client, first.CallId)
	third := startCall(t, client, "acc-sbclimit", "35551234567")
	if !third.Allowed {
		t.Fatalf("after release denied: %+v", third)
	}
}

// TestSbcOutageFailClosed: SBC errors deny with sbc_unavailable.
func TestSbcOutageFailClosed(t *testing.T) {
	seed(t, "acc-sbcout", 1000, "3555", "1.000000")
	rc := routingClientFor(t)
	seedLcr(t, rc, "3555", "trunk-sbco", 2)
	client := startSwitchingAll(t, chargingAddr(), nil,
		routingClient{rc}, &fakeSbc{limit: 1, err: errors.New("sbc down")})
	resp := startCall(t, client, "acc-sbcout", "35551234567")
	if resp.Allowed || resp.Reason != "sbc_unavailable" {
		t.Fatalf("want sbc_unavailable deny, got %+v", resp)
	}
}

// TestSbcReceivesAccountID: switching forwards the StartCall account id to the
// SBC CheckCall request so fraud checks can be scoped to the caller.
func TestSbcReceivesAccountID(t *testing.T) {
	seed(t, "acc-sbc-account", 1000, "3555", "1.000000")
	rc := routingClientFor(t)
	seedLcr(t, rc, "3555", "trunk-sbc-account", 2)
	fsb := &fakeSbc{limit: 1}
	client := startSwitchingAll(t, chargingAddr(), nil, routingClient{rc}, fsb)
	resp := startCall(t, client, "acc-sbc-account", "35551234567")
	if !resp.Allowed {
		t.Fatalf("call denied: %+v", resp)
	}
	stopCall(t, client, resp.CallId)
	fsb.mu.Lock()
	defer fsb.mu.Unlock()
	if fsb.lastAccountID != "acc-sbc-account" {
		t.Fatalf("SBC account id = %q", fsb.lastAccountID)
	}
}

// stopCall stops a call, expecting success.
func stopCall(t *testing.T, client *grpc.ClientConn, callID string) {
	t.Helper()
	st, err := pb.NewSwitchingClient(client).StopCall(context.Background(),
		&pb.StopCallRequest{CallId: callID})
	if err != nil {
		t.Fatal(err)
	}
	if !st.Stopped {
		t.Fatal("StopCall returned false")
	}
}

// waitReleased blocks until the call streams its terminal event.
func waitReleased(t *testing.T, client *grpc.ClientConn, callID string) {
	t.Helper()
	evs := collect(t, client, callID, 10*time.Second)
	if len(evs) == 0 || (evs[len(evs)-1].Type != pb.CallEvent_RELEASED &&
		evs[len(evs)-1].Type != pb.CallEvent_TERMINATED) {
		t.Fatalf("no terminal event: %+v", evs)
	}
}

func newStateTestCall(reg *Registry, id string, start time.Time) *call {
	c := &call{id: id, accountID: "a1", destination: "35551234567", cli: "cli", start: start, stop: make(chan struct{})}
	c.cond = sync.NewCond(&c.mu)
	reg.calls[id] = c
	return c
}

func TestAnswerFirstAndReplayPreservesTimestamp(t *testing.T) {
	reg := NewRegistry()
	start := time.Now().Add(-time.Second)
	c := newStateTestCall(reg, "c1", start)
	answeredAt := start.Add(100 * time.Millisecond)

	answered, already, err := reg.AnswerCall("c1", answeredAt)
	if err != nil || !answered || already {
		t.Fatalf("first answer = (%v, %v, %v), want (true, false, nil)", answered, already, err)
	}
	answered, already, err = reg.AnswerCall("c1", answeredAt.Add(time.Second))
	if err != nil || !answered || !already {
		t.Fatalf("answer replay = (%v, %v, %v), want (true, true, nil)", answered, already, err)
	}
	got := buildCDR(c, "normal", 0, time.Now())
	if got.GetAnswerState() != mediationpb.AnswerState_ANSWERED || got.GetAnsweredAtMs() != answeredAt.UnixMilli() {
		t.Fatalf("answer replay changed CDR snapshot: %+v", got)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.events) != 1 || c.events[0].GetType() != pb.CallEvent_ANSWERED {
		t.Fatalf("answer events = %+v, want exactly one ANSWERED", c.events)
	}
}

func TestAnswerZeroTimestampUsesReceiveTime(t *testing.T) {
	reg := NewRegistry()
	c := newStateTestCall(reg, "c1", time.Now().Add(-time.Second))
	before := time.Now()
	answered, already, err := reg.AnswerCall("c1", time.Time{})
	after := time.Now()
	if err != nil || !answered || already {
		t.Fatalf("zero-time answer = (%v, %v, %v), want (true, false, nil)", answered, already, err)
	}
	c.mu.Lock()
	answeredAt := c.answeredAt
	c.mu.Unlock()
	if answeredAt.Before(before) || answeredAt.After(after) {
		t.Fatalf("answer timestamp %s outside receive window [%s, %s]", answeredAt, before, after)
	}
	if got := buildCDR(c, "normal", 0, time.Now()); got.GetAnsweredAtMs() == 0 {
		t.Fatal("zero-time answer did not store its receive-time timestamp")
	}
}

func TestAnswerRejectsTimestampBeforeStart(t *testing.T) {
	reg := NewRegistry()
	start := time.Now()
	c := newStateTestCall(reg, "c1", start)
	answered, already, err := reg.AnswerCall("c1", start.Add(-time.Millisecond))
	if err == nil || answered || already {
		t.Fatalf("pre-start answer = (%v, %v, %v), want (false, false, error)", answered, already, err)
	}
	got := buildCDR(c, "normal", 0, time.Now())
	if got.GetAnswerState() != mediationpb.AnswerState_ANSWER_UNKNOWN || got.GetAnsweredAtMs() != 0 {
		t.Fatalf("pre-start answer changed state: %+v", got)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.events) != 0 {
		t.Fatalf("pre-start answer emitted events: %+v", c.events)
	}
}

func TestAnswerUnknownAndPostStop(t *testing.T) {
	reg := NewRegistry()
	answered, already, err := reg.AnswerCall("missing", time.Now())
	if err != nil || answered || already {
		t.Fatalf("unknown answer = (%v, %v, %v), want (false, false, nil)", answered, already, err)
	}

	start := time.Now().Add(-time.Second)
	answeredCall := newStateTestCall(reg, "answered", start)
	answeredAt := start.Add(100 * time.Millisecond)
	if answered, already, err = reg.AnswerCall("answered", answeredAt); err != nil || !answered || already {
		t.Fatalf("initial answer = (%v, %v, %v)", answered, already, err)
	}
	reg.StopCallWithOutcome("answered", "normal", pb.AnswerState_ANSWER_UNKNOWN)
	answered, already, err = reg.AnswerCall("answered", answeredAt.Add(time.Second))
	if err != nil || answered || !already {
		t.Fatalf("answered post-stop = (%v, %v, %v), want (false, true, nil)", answered, already, err)
	}
	got := buildCDR(answeredCall, "normal", 0, time.Now())
	if got.GetAnswerState() != mediationpb.AnswerState_ANSWERED || got.GetAnsweredAtMs() != answeredAt.UnixMilli() {
		t.Fatalf("post-stop answer changed answered CDR: %+v", got)
	}
	answeredCall.mu.Lock()
	if len(answeredCall.events) != 1 || answeredCall.events[0].GetType() != pb.CallEvent_ANSWERED {
		t.Fatalf("post-stop answer emitted an event: %+v", answeredCall.events)
	}
	answeredCall.mu.Unlock()

	unansweredCall := newStateTestCall(reg, "unanswered", start)
	reg.StopCallWithOutcome("unanswered", "cancelled", pb.AnswerState_UNANSWERED)
	answered, already, err = reg.AnswerCall("unanswered", time.Now())
	if err != nil || answered || already {
		t.Fatalf("unanswered post-stop = (%v, %v, %v), want (false, false, nil)", answered, already, err)
	}
	got = buildCDR(unansweredCall, "normal", 0, time.Now())
	if got.GetAnswerState() != mediationpb.AnswerState_UNANSWERED || got.GetAnsweredAtMs() != 0 {
		t.Fatalf("post-stop answer changed unanswered CDR: %+v", got)
	}
	unansweredCall.mu.Lock()
	if len(unansweredCall.events) != 0 {
		t.Fatalf("post-stop answer emitted an event: %+v", unansweredCall.events)
	}
	unansweredCall.mu.Unlock()
}

func TestTerminalStopReasonsAreFirstWins(t *testing.T) {
	for _, reason := range []string{"cancelled", "no_answer", "busy", "failed"} {
		t.Run(reason, func(t *testing.T) {
			reg := NewRegistry()
			c := newStateTestCall(reg, "c1", time.Now().Add(-time.Second))
			if !reg.StopCallWithOutcome("c1", reason, pb.AnswerState_UNANSWERED) {
				t.Fatal("first stop returned false")
			}
			if !reg.StopCallWithOutcome("c1", "normal", pb.AnswerState_ANSWER_UNKNOWN) {
				t.Fatal("duplicate stop on a known call returned false")
			}
			got := buildCDR(c, "normal", 0, time.Now())
			if got.GetEndReason() != reason || got.GetAnswerState() != mediationpb.AnswerState_UNANSWERED {
				t.Fatalf("later stop changed terminal outcome: %+v", got)
			}
		})
	}
}

func TestTerminalEmptyStopCompatibility(t *testing.T) {
	reg := NewRegistry()
	c := newStateTestCall(reg, "c1", time.Now().Add(-time.Second))
	if !reg.StopCall("c1") {
		t.Fatal("empty stop returned false")
	}
	got := buildCDR(c, "normal", 0, time.Now())
	if got.GetEndReason() != "normal" || got.GetAnswerState() != mediationpb.AnswerState_ANSWER_UNKNOWN || got.GetAnsweredAtMs() != 0 {
		t.Fatalf("empty stop compatibility changed: %+v", got)
	}
}

func TestTerminalUnknownDoesNotDowngradeAnswered(t *testing.T) {
	for _, requested := range []pb.AnswerState{pb.AnswerState_ANSWER_UNKNOWN, pb.AnswerState_UNANSWERED} {
		t.Run(requested.String(), func(t *testing.T) {
			reg := NewRegistry()
			start := time.Now().Add(-time.Second)
			c := newStateTestCall(reg, "c1", start)
			answeredAt := start.Add(100 * time.Millisecond)
			if _, _, err := reg.AnswerCall("c1", answeredAt); err != nil {
				t.Fatal(err)
			}
			reg.StopCallWithOutcome("c1", "normal", requested)
			got := buildCDR(c, "normal", 0, time.Now())
			if got.GetAnswerState() != mediationpb.AnswerState_ANSWERED || got.GetAnsweredAtMs() != answeredAt.UnixMilli() {
				t.Fatalf("terminal state %s downgraded answer: %+v", requested, got)
			}
		})
	}
}

type terminalCDRs struct {
	mu   sync.Mutex
	rows []*mediationpb.CallCdr
}

func (p *terminalCDRs) PublishCDR(_ context.Context, c *mediationpb.CallCdr) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rows = append(p.rows, c)
	return nil
}

func (p *terminalCDRs) snapshot() []*mediationpb.CallCdr {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]*mediationpb.CallCdr(nil), p.rows...)
}

type terminalCharging struct {
	chargingpb.UnimplementedChargingServer
	deny    bool
	err     error
	started chan struct{}
	unblock chan struct{}
	once    sync.Once
}

func (s *terminalCharging) Authorize(context.Context, *chargingpb.AuthorizeRequest) (*chargingpb.AuthorizeResponse, error) {
	return &chargingpb.AuthorizeResponse{Allow: true, SessionId: "session-1", MaxSeconds: 60}, nil
}

func (s *terminalCharging) Charge(context.Context, *chargingpb.ChargeRequest) (*chargingpb.ChargeResponse, error) {
	if s.started != nil {
		s.once.Do(func() { close(s.started) })
	}
	if s.unblock != nil {
		<-s.unblock
	}
	if s.err != nil {
		return nil, s.err
	}
	return &chargingpb.ChargeResponse{Applied: true, Denied: s.deny}, nil
}

func (s *terminalCharging) Release(context.Context, *chargingpb.ReleaseRequest) (*chargingpb.ReleaseResponse, error) {
	return &chargingpb.ReleaseResponse{Released: true}, nil
}

func startTerminalCharging(t *testing.T, chargingServer *terminalCharging) *grpc.ClientConn {
	t.Helper()
	lis := bufconn.Listen(1024 * 1024)
	srv := grpc.NewServer()
	chargingpb.RegisterChargingServer(srv, chargingServer)
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)
	cc, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cc.Close() })
	return cc
}

func startTerminalCall(t *testing.T, reg *Registry, cc *grpc.ClientConn) string {
	t.Helper()
	res, err := reg.StartCall(context.Background(), cc, &pb.StartCallRequest{AccountId: "a1", Destination: "35551234567"})
	if err != nil || !res.GetAllowed() {
		t.Fatalf("start call = (%+v, %v)", res, err)
	}
	return res.GetCallId()
}

func waitTerminalCall(t *testing.T, reg *Registry, id string) {
	t.Helper()
	reg.mu.Lock()
	c := reg.calls[id]
	reg.mu.Unlock()
	if c == nil {
		t.Fatal("call disappeared before completion")
	}
	done := make(chan struct{})
	go func() {
		c.doneWait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("call did not finish")
	}
}

func TestTerminalConcurrentAnswerStopPublishesOneCDR(t *testing.T) {
	for i := 0; i < 20; i++ {
		t.Run(fmt.Sprintf("race-%02d", i), func(t *testing.T) {
			pub := &terminalCDRs{}
			reg := NewRegistryWithCDRs(pub)
			cc := startTerminalCharging(t, &terminalCharging{})
			id := startTerminalCall(t, reg, cc)
			start := make(chan struct{})
			var answered bool
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				answered, _, _ = reg.AnswerCall(id, time.Now())
			}()
			go func() {
				defer wg.Done()
				<-start
				reg.StopCallWithOutcome(id, "busy", pb.AnswerState_UNANSWERED)
			}()
			close(start)
			wg.Wait()
			waitTerminalCall(t, reg, id)
			reg.StopCallWithOutcome(id, "normal", pb.AnswerState_ANSWER_UNKNOWN)
			rows := pub.snapshot()
			if len(rows) != 1 {
				t.Fatalf("published %d CDRs, want exactly one", len(rows))
			}
			got := rows[0]
			if got.GetEndReason() != "busy" {
				t.Fatalf("terminal reason = %q, want busy", got.GetEndReason())
			}
			if answered {
				if got.GetAnswerState() != mediationpb.AnswerState_ANSWERED || got.GetAnsweredAtMs() == 0 {
					t.Fatalf("accepted answer missing from CDR: %+v", got)
				}
			} else if got.GetAnswerState() != mediationpb.AnswerState_UNANSWERED || got.GetAnsweredAtMs() != 0 {
				t.Fatalf("rejected answer leaked into CDR: %+v", got)
			}
		})
	}
}

func TestTerminalOCSPathsPublishOneCDR(t *testing.T) {
	for _, tc := range []struct {
		name     string
		charging *terminalCharging
		reason   string
	}{
		{name: "balance exhaustion", charging: &terminalCharging{deny: true}, reason: "balance_exhausted"},
		{name: "OCS failure", charging: &terminalCharging{err: errors.New("OCS unavailable")}, reason: "ocs_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pub := &terminalCDRs{}
			reg := NewRegistryWithCDRs(pub)
			cc := startTerminalCharging(t, tc.charging)
			id := startTerminalCall(t, reg, cc)
			answeredAt := time.Now()
			answered, already, err := reg.AnswerCall(id, answeredAt)
			if err != nil || !answered || already {
				t.Fatalf("answer before OCS termination = (%v, %v, %v)", answered, already, err)
			}
			waitTerminalCall(t, reg, id)
			answered, already, err = reg.AnswerCall(id, answeredAt.Add(time.Second))
			if err != nil || answered || !already {
				t.Fatalf("answer after OCS termination = (%v, %v, %v)", answered, already, err)
			}
			reg.StopCallWithOutcome(id, "busy", pb.AnswerState_UNANSWERED)
			rows := pub.snapshot()
			if len(rows) != 1 {
				t.Fatalf("published %d CDRs, want exactly one", len(rows))
			}
			got := rows[0]
			if got.GetEndReason() != tc.reason || got.GetAnswerState() != mediationpb.AnswerState_ANSWERED ||
				got.GetAnsweredAtMs() != answeredAt.UnixMilli() {
				t.Fatalf("later callbacks changed OCS terminal CDR: %+v", got)
			}
		})
	}
}

func TestTerminalConcurrentOCSAndStopPublishesOneCDR(t *testing.T) {
	for _, tc := range []struct {
		name     string
		charging *terminalCharging
		reason   string
	}{
		{name: "balance exhaustion", charging: &terminalCharging{deny: true}, reason: "balance_exhausted"},
		{name: "OCS failure", charging: &terminalCharging{err: errors.New("OCS unavailable")}, reason: "ocs_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.charging.started = make(chan struct{})
			tc.charging.unblock = make(chan struct{})
			pub := &terminalCDRs{}
			reg := NewRegistryWithCDRs(pub)
			cc := startTerminalCharging(t, tc.charging)
			id := startTerminalCall(t, reg, cc)
			select {
			case <-tc.charging.started:
			case <-time.After(3 * time.Second):
				t.Fatal("first charge did not start")
			}

			start := make(chan struct{})
			var answered bool
			var wg sync.WaitGroup
			wg.Add(3)
			go func() {
				defer wg.Done()
				<-start
				answered, _, _ = reg.AnswerCall(id, time.Now())
			}()
			go func() {
				defer wg.Done()
				<-start
				reg.StopCallWithOutcome(id, "busy", pb.AnswerState_UNANSWERED)
			}()
			go func() {
				defer wg.Done()
				<-start
				close(tc.charging.unblock)
			}()
			close(start)
			wg.Wait()
			waitTerminalCall(t, reg, id)
			reg.StopCallWithOutcome(id, "normal", pb.AnswerState_ANSWER_UNKNOWN)

			rows := pub.snapshot()
			if len(rows) != 1 {
				t.Fatalf("published %d CDRs, want exactly one", len(rows))
			}
			got := rows[0]
			if got.GetEndReason() != "busy" && got.GetEndReason() != tc.reason {
				t.Fatalf("terminal reason = %q, want busy or %q", got.GetEndReason(), tc.reason)
			}
			if answered {
				if got.GetAnswerState() != mediationpb.AnswerState_ANSWERED || got.GetAnsweredAtMs() == 0 {
					t.Fatalf("accepted answer missing from raced CDR: %+v", got)
				}
			} else if got.GetAnswerState() == mediationpb.AnswerState_ANSWERED || got.GetAnsweredAtMs() != 0 {
				t.Fatalf("rejected answer leaked into raced CDR: %+v", got)
			}
		})
	}
}
