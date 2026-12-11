package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	kgo "github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	pb "omnifoni/mediation/gen/mediationpb"
)

func kafkaBrokers() []string {
	if s := os.Getenv("MEDIATION_KAFKA"); s != "" {
		return []string{s}
	}
	return []string{"localhost:9092"}
}

func dsn() string {
	if s := os.Getenv("MEDIATION_DSN"); s != "" {
		return s
	}
	return "postgres://postgres:dev-only@localhost:5432/mediation"
}

func newKafka(t *testing.T) *kgo.Client {
	t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(kafkaBrokers()...))
	if err != nil {
		t.Skip("kafka unavailable:", err)
	}
	t.Cleanup(cl.Close)
	return cl
}

func newPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), dsn())
	if err != nil {
		t.Skip("postgres unavailable:", err)
	}
	t.Cleanup(pool.Close)
	if err := Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `TRUNCATE cdrs`); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestPipelineTopicsAreIsolated(t *testing.T) {
	normalized, rejected := pipelineTopics(t)
	if normalized == "cdrs.normalized" || rejected == "cdrs.rejected" {
		t.Fatalf("pipeline tests reused shared topics: normalized=%q rejected=%q", normalized, rejected)
	}
	if normalized == rejected {
		t.Fatalf("pipeline tests reused one topic: %q", normalized)
	}
}

type recordingTopicCreator struct {
	created   []string
	configs   []map[string]*string
	topics    kadm.TopicDetails
	retention map[string]string
	altered   []string
}

func (r *recordingTopicCreator) CreateTopics(_ context.Context, _ int32, _ int16, configs map[string]*string, topics ...string) (kadm.CreateTopicResponses, error) {
	r.created = append(r.created, topics...)
	r.configs = append(r.configs, configs)
	if r.topics == nil {
		r.topics = kadm.TopicDetails{}
	}
	if r.retention == nil {
		r.retention = map[string]string{}
	}
	for _, topic := range topics {
		r.topics[topic] = kadm.TopicDetail{}
		if v, ok := configs["retention.ms"]; ok && v != nil {
			r.retention[topic] = *v
		}
	}
	return kadm.CreateTopicResponses{}, nil
}

func (r *recordingTopicCreator) ListTopics(_ context.Context, _ ...string) (kadm.TopicDetails, error) {
	return r.topics, nil
}

func (r *recordingTopicCreator) DescribeTopicConfigs(_ context.Context, topics ...string) (kadm.ResourceConfigs, error) {
	var out kadm.ResourceConfigs
	for _, topic := range topics {
		value := r.retention[topic]
		out = append(out, kadm.ResourceConfig{Name: topic, Configs: []kadm.Config{
			{Key: "retention.ms", Value: &value},
		}})
	}
	return out, nil
}

func (r *recordingTopicCreator) AlterTopicConfigs(_ context.Context, configs []kadm.AlterConfig, topics ...string) (kadm.AlterConfigsResponses, error) {
	if r.retention == nil {
		r.retention = map[string]string{}
	}
	var resps kadm.AlterConfigsResponses
	for _, topic := range topics {
		for _, c := range configs {
			if c.Name == "retention.ms" && c.Value != nil {
				r.retention[topic] = *c.Value
			}
		}
		r.altered = append(r.altered, topic)
		resps = append(resps, kadm.AlterConfigsResponse{Name: topic})
	}
	return resps, nil
}

// TestEnsureCDRTopicsAppliesRetention: the first ensure creates the topic with
// the 90-day cdr retention; the second is a no-op.
func TestEnsureCDRTopicsAppliesRetention(t *testing.T) {
	normalized, _ := pipelineTopics(t)
	admin := &recordingTopicCreator{}
	if err := ensureCDRTopics(context.Background(), admin, normalized); err != nil {
		t.Fatal(err)
	}
	if len(admin.created) != 1 || admin.created[0] != normalized {
		t.Fatalf("created = %v, want [%q]", admin.created, normalized)
	}
	if len(admin.configs) != 1 {
		t.Fatalf("configs recorded = %d, want 1", len(admin.configs))
	}
	if got := admin.configs[0]["retention.ms"]; got == nil || *got != cdrTopicRetentionMS {
		t.Fatalf("retention.ms = %v, want %q", got, cdrTopicRetentionMS)
	}

	if err := ensureCDRTopics(context.Background(), admin, normalized); err != nil {
		t.Fatal(err)
	}
	if len(admin.created) != 1 {
		t.Fatalf("second ensure created %v, want no-op", admin.created[1:])
	}
}

// TestEnsureCDRTopicsReconcilesExisting: an existing topic with a different
// retention is aligned, unless RETENTION_KAFKA_HOLD pauses native retention.
func TestEnsureCDRTopicsReconcilesExisting(t *testing.T) {
	topic := "cdrs.normalized-test-" + uuid.New().String()
	admin := &recordingTopicCreator{
		topics:    kadm.TopicDetails{topic: {}},
		retention: map[string]string{topic: "123456"},
	}
	if err := ensureCDRTopics(context.Background(), admin, topic); err != nil {
		t.Fatal(err)
	}
	if got := admin.retention[topic]; got != cdrTopicRetentionMS {
		t.Fatalf("reconciled retention.ms = %q, want %q", got, cdrTopicRetentionMS)
	}
	if len(admin.altered) != 1 || admin.altered[0] != topic {
		t.Fatalf("altered = %v, want [%q]", admin.altered, topic)
	}

	t.Setenv(cdrRetentionHoldEnv, "true")
	held := "cdrs.normalized-test-" + uuid.New().String()
	admin.topics[held] = kadm.TopicDetail{}
	admin.retention[held] = "123456"
	if err := ensureCDRTopics(context.Background(), admin, held); err != nil {
		t.Fatal(err)
	}
	if got := admin.retention[held]; got != "123456" {
		t.Fatalf("held retention.ms = %q, want 123456 untouched", got)
	}
	if len(admin.altered) != 1 {
		t.Fatalf("held topic was altered: %v", admin.altered[1:])
	}
}

// failingTopicAdmin makes ListTopics fail like an unreachable broker.
type failingTopicAdmin struct{ topicAdmin }

func (failingTopicAdmin) ListTopics(context.Context, ...string) (kadm.TopicDetails, error) {
	return nil, errors.New("kafka unreachable")
}

// TestEnsureCDRTopicsBootIsNonFatal: a Kafka outage at boot only logs.
func TestEnsureCDRTopicsBootIsNonFatal(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	ensureCDRTopicsBestEffort(context.Background(), failingTopicAdmin{}, "cdrs.raw")
	if !strings.Contains(buf.String(), "not ensured") {
		t.Fatalf("expected a warning, got: %s", buf.String())
	}
}

func TestEnsureTopicsUsesOnlyRequestedNames(t *testing.T) {
	normalized, rejected := pipelineTopics(t)
	admin := &recordingTopicCreator{topics: kadm.TopicDetails{
		normalized: kadm.TopicDetail{},
		rejected:   kadm.TopicDetail{},
	}}
	ensureTopics(t, admin, normalized, rejected)

	created := map[string]bool{}
	for _, topic := range admin.created {
		if topic == "cdrs.normalized" || topic == "cdrs.rejected" {
			t.Fatalf("shared topic was touched: %q", topic)
		}
		created[topic] = true
	}
	for _, topic := range []string{normalized, rejected} {
		if !created[topic] {
			t.Fatalf("topic %q was not created", topic)
		}
	}
}

func pipelineTopics(t *testing.T) (string, string) {
	t.Helper()
	id := uuid.New().String()
	return "cdrs.normalized-test-" + id, "cdrs.rejected-test-" + id
}

type topicCreator interface {
	CreateTopics(context.Context, int32, int16, map[string]*string, ...string) (kadm.CreateTopicResponses, error)
	ListTopics(context.Context, ...string) (kadm.TopicDetails, error)
}

func ensureTopics(t *testing.T, admin topicCreator, topics ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	created, err := admin.CreateTopics(ctx, 1, 1, nil, topics...)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range created.Sorted() {
		if c.Err != nil && !errors.Is(c.Err, kerr.TopicAlreadyExists) {
			t.Fatal(c.Err)
		}
	}
	for ctx.Err() == nil {
		details, err := admin.ListTopics(ctx, topics...)
		if err != nil {
			t.Fatal(err)
		}
		if len(details) == len(topics) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("test topics not ready:", ctx.Err())
}

func createTestTopics(t *testing.T, cl *kgo.Client, topics ...string) {
	t.Helper()
	admin := kadm.NewClient(cl)
	ensureTopics(t, admin, topics...)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := admin.DeleteTopics(ctx, topics...); err != nil {
			t.Logf("delete test topics: %v", err)
		}
	})
}

// cdrRecord builds a raw record like Switching would publish.
func cdrRecord(t *testing.T, topic string, c *pb.CallCdr) *kgo.Record {
	t.Helper()
	v, err := proto.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return &kgo.Record{Topic: topic, Key: []byte(c.GetCallId()), Value: v}
}

// readRecords consumes a topic from the start with a unique group until it
// has want records or the timeout hits.
func readRecords(t *testing.T, topic string, want int) []*kgo.Record {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cl, err := kgo.NewClient(
		kgo.SeedBrokers(kafkaBrokers()...),
		kgo.ConsumerGroup("mediation-test-"+uuid.New().String()),
		kgo.ConsumeTopics(topic),
		kgo.ConsumeStartOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	var recs []*kgo.Record
	for len(recs) < want && ctx.Err() == nil {
		f := cl.PollRecords(ctx, 100)
		for iter := f.RecordIter(); !iter.Done(); {
			recs = append(recs, iter.Next())
		}
	}
	return recs
}

// TestHandlePipeline: valid, duplicate, malformed, and invalid records produce
// exactly one normalized record and two rejected records.
func TestHandlePipeline(t *testing.T) {
	pool := newPool(t)
	cl := newKafka(t)
	normalizedTopic, rejectedTopic := pipelineTopics(t)
	createTestTopics(t, cl, normalizedTopic, rejectedTopic)
	p := NewProcessor(pool, cl, normalizedTopic, rejectedTopic)
	ctx := context.Background()

	valid := &pb.CallCdr{CallId: "c-1", AccountId: "a-1", Destination: "35551234567", EndReason: "normal", ChargedSeconds: 5, TrunkId: "trunk-a"}
	valid2 := &pb.CallCdr{CallId: "c-2", AccountId: "a-1", Destination: "35551234567", EndReason: "balance_exhausted", ChargedSeconds: 3}
	recs := []*kgo.Record{
		cdrRecord(t, "cdrs.raw", valid),
		cdrRecord(t, "cdrs.raw", valid), // duplicate of the same call
		cdrRecord(t, "cdrs.raw", valid2),
		&kgo.Record{Topic: "cdrs.raw", Key: []byte("bad"), Value: []byte("not-proto")},
		cdrRecord(t, "cdrs.raw", &pb.CallCdr{AccountId: "a-2", EndReason: "normal"}), // no call_id
	}
	for _, rec := range recs {
		if err := p.Handle(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}

	norm := readRecords(t, normalizedTopic, 2)
	if len(norm) != 2 {
		t.Fatalf("normalized count %d, want 2", len(norm))
	}
	for _, r := range norm {
		if len(r.Headers) != 0 {
			t.Fatalf("normalized record carries headers: %+v", r.Headers)
		}
		var c pb.CallCdr
		if err := proto.Unmarshal(r.Value, &c); err != nil {
			t.Fatal(err)
		}
		if c.CallId == "c-1" && c.TrunkId != "trunk-a" {
			t.Fatalf("normalized CDR lost trunk_id: %+v", &c)
		}
		if c.CallId != "c-1" && c.CallId != "c-2" {
			t.Fatalf("unexpected call in normalized: %q", c.CallId)
		}
	}
	if c1 := norm[0]; string(c1.Key) != "c-1" || string(norm[1].Key) != "c-2" {
		t.Fatalf("normalized order/keys wrong: %q, %q", norm[0].Key, norm[1].Key)
	}

	rej := readRecords(t, rejectedTopic, 2)
	if len(rej) != 2 {
		t.Fatalf("rejected count %d, want 2", len(rej))
	}
	reasons := map[string]bool{}
	for _, r := range rej {
		for _, h := range r.Headers {
			if h.Key == "reason" {
				reasons[string(h.Value)] = true
			}
		}
	}
	if !reasons["decode_error"] || !reasons["missing_call_id"] {
		t.Fatalf("rejected reasons %v, want decode_error and missing_call_id", reasons)
	}

	// Ledger state: both valid calls marked published.
	for _, id := range []string{"c-1", "c-2"} {
		var published bool
		if err := pool.QueryRow(ctx, `SELECT published FROM cdrs WHERE call_id = $1`, id).Scan(&published); err != nil {
			t.Fatal(err)
		}
		if !published {
			t.Fatalf("call %s not marked published", id)
		}
	}
}

// TestHandleCarrierEventDedup: the carrier event id is the idempotency key for
// mobile xDRs, even when a re-delivery carries a different call id.
func TestHandleCarrierEventDedup(t *testing.T) {
	pool := newPool(t)
	cl := newKafka(t)
	normalizedTopic, rejectedTopic := pipelineTopics(t)
	createTestTopics(t, cl, normalizedTopic, rejectedTopic)
	p := NewProcessor(pool, cl, normalizedTopic, rejectedTopic)
	ctx := context.Background()

	mobile := &pb.CallCdr{CallId: "mobile-1", AccountId: "a-1", EndReason: "normal",
		ServiceType: "data", Msisdn: "27821110000", BytesUp: 10, BytesDown: 20,
		CarrierEventId: "carrier-evt-1"}
	redelivered := &pb.CallCdr{CallId: "mobile-1-retry", AccountId: "a-1", EndReason: "normal",
		ServiceType: "data", Msisdn: "27821110000", BytesUp: 10, BytesDown: 20,
		CarrierEventId: "carrier-evt-1"}
	for _, rec := range []*kgo.Record{cdrRecord(t, "cdrs.raw", mobile), cdrRecord(t, "cdrs.raw", redelivered)} {
		if err := p.Handle(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	if norm := readRecords(t, normalizedTopic, 1); len(norm) != 1 {
		t.Fatalf("normalized count %d, want 1", len(norm))
	}
	var rows int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM cdrs WHERE carrier_event_id = 'carrier-evt-1'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("carrier event ledger rows = %d, want 1", rows)
	}
}

// TestHandleAnswerStateCompatibility: old zero-value and new answered/unanswered
// CDRs validate, normalized records keep byte-identical payloads (mediation
// never rewrites the CDR), and malformed answer metadata is dead-lettered.
func TestHandleAnswerStateCompatibility(t *testing.T) {
	pool := newPool(t)
	cl := newKafka(t)
	normalizedTopic, rejectedTopic := pipelineTopics(t)
	createTestTopics(t, cl, normalizedTopic, rejectedTopic)
	p := NewProcessor(pool, cl, normalizedTopic, rejectedTopic)
	ctx := context.Background()

	const start = int64(1_000_000)
	const end = start + 60_000
	valid := []*pb.CallCdr{
		{CallId: "c-old", AccountId: "a-1", StartedAtMs: start, EndedAtMs: end, EndReason: "normal"},
		{CallId: "c-answered", AccountId: "a-1", StartedAtMs: start, EndedAtMs: end, EndReason: "normal",
			AnswerState: pb.AnswerState_ANSWERED, AnsweredAtMs: start + 5000},
		{CallId: "c-unanswered", AccountId: "a-1", StartedAtMs: start, EndedAtMs: end, EndReason: "no_answer",
			AnswerState: pb.AnswerState_UNANSWERED},
	}
	want := map[string][]byte{}
	for _, c := range valid {
		rec := cdrRecord(t, "cdrs.raw", c)
		want[c.GetCallId()] = rec.Value
		if err := p.Handle(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}

	norm := readRecords(t, normalizedTopic, len(valid))
	if len(norm) != len(valid) {
		t.Fatalf("normalized count %d, want %d", len(norm), len(valid))
	}
	for _, r := range norm {
		key := string(r.Key)
		if !bytes.Equal(r.Value, want[key]) {
			t.Fatalf("normalized payload for %s was transformed", key)
		}
		var c pb.CallCdr
		if err := proto.Unmarshal(r.Value, &c); err != nil {
			t.Fatal(err)
		}
		if key == "c-old" && c.GetAnswerState() != pb.AnswerState_ANSWER_UNKNOWN {
			t.Fatalf("old CDR decoded as %v, want ANSWER_UNKNOWN", c.GetAnswerState())
		}
	}

	invalid := []struct {
		name   string
		c      *pb.CallCdr
		reason string
	}{
		{"answered missing timestamp", &pb.CallCdr{CallId: "bad-1", AccountId: "a-1", StartedAtMs: start, EndedAtMs: end,
			EndReason: "normal", AnswerState: pb.AnswerState_ANSWERED}, "missing_answered_at"},
		{"answered out of range", &pb.CallCdr{CallId: "bad-2", AccountId: "a-1", StartedAtMs: start, EndedAtMs: end,
			EndReason: "normal", AnswerState: pb.AnswerState_ANSWERED, AnsweredAtMs: end + 1}, "answered_at_out_of_range"},
		{"invalid enum", &pb.CallCdr{CallId: "bad-3", AccountId: "a-1", StartedAtMs: start, EndedAtMs: end,
			EndReason: "normal", AnswerState: pb.AnswerState(9)}, "unknown_answer_state"},
	}
	for _, tc := range invalid {
		if err := p.Handle(ctx, cdrRecord(t, "cdrs.raw", tc.c)); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
	rej := readRecords(t, rejectedTopic, len(invalid))
	if len(rej) != len(invalid) {
		t.Fatalf("rejected count %d, want %d", len(rej), len(invalid))
	}
	reasons := map[string]bool{}
	for _, r := range rej {
		for _, h := range r.Headers {
			if h.Key == "reason" {
				reasons[string(h.Value)] = true
			}
		}
	}
	for _, tc := range invalid {
		if !reasons[tc.reason] {
			t.Fatalf("%s: rejected reasons %v missing %q", tc.name, reasons, tc.reason)
		}
	}
}

// TestHandleReplaySkips: re-handling an already-published record emits nothing.
func TestHandleReplaySkips(t *testing.T) {
	pool := newPool(t)
	cl := newKafka(t)
	normalizedTopic, rejectedTopic := pipelineTopics(t)
	createTestTopics(t, cl, normalizedTopic, rejectedTopic)
	p := NewProcessor(pool, cl, normalizedTopic, rejectedTopic)
	ctx := context.Background()
	c := &pb.CallCdr{CallId: "c-replay", AccountId: "a-1", EndReason: "normal"}
	rec := cdrRecord(t, "cdrs.raw", c)
	if err := p.Handle(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if err := p.Handle(ctx, rec); err != nil {
		t.Fatal(err)
	}
	norm := readRecords(t, normalizedTopic, 1)
	count := 0
	for _, r := range norm {
		if string(r.Key) == "c-replay" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("c-replay appears %d times, want 1", count)
	}
}
