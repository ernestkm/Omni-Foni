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
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	kgo "github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"google.golang.org/protobuf/proto"

	mediationpb "omnifoni/mediation/gen/mediationpb"
	pb "omnifoni/switching/gen/switchingpb"
)

func kafkaAddr() string {
	if s := os.Getenv("SWITCHING_KAFKA"); s != "" {
		return s
	}
	return "localhost:9092"
}

// ensureTopic pre-creates cdrs.raw so ProduceSync never races auto-create;
// existing topics are tolerated.
func ensureTopic(t *testing.T, cl *kgo.Client, topic string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	admin := kadm.NewClient(cl)
	created, err := admin.CreateTopics(ctx, 1, 1, nil, topic)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range created.Sorted() {
		if c.Err != nil && !errors.Is(c.Err, kerr.TopicAlreadyExists) {
			t.Fatal(c.Err)
		}
	}
	for ctx.Err() == nil {
		details, err := admin.ListTopics(ctx, topic)
		if err != nil {
			t.Fatal(err)
		}
		if d, ok := details[topic]; ok && d.Err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("topic not ready:", ctx.Err())
}

// TestCDREmittedOnStop: stopping a call lands exactly one CDR on cdrs.raw
// with the call's fields.
func TestCDREmittedOnStop(t *testing.T) {
	seed(t, "acc-cdr", 1000, "3555", "1.000000")

	prod, err := kgo.NewClient(kgo.SeedBrokers(kafkaAddr()))
	if err != nil {
		t.Skip("kafka unavailable:", err)
	}
	t.Cleanup(prod.Close)
	ensureTopic(t, prod, "cdrs.raw")

	client := startSwitchingWithCDR(t, chargingAddr(), &kafkaCDRs{topic: "cdrs.raw", prod: prod})

	resp := startCall(t, client, "acc-cdr", "35551234567")
	if !resp.Allowed {
		t.Fatalf("denied: %+v", resp)
	}
	answeredAt := answerTimestamp()
	if _, err := pb.NewSwitchingClient(client).AnswerCall(context.Background(),
		&pb.AnswerCallRequest{CallId: resp.CallId, AnsweredAtMs: answeredAt}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := pb.NewSwitchingClient(client).StopCall(context.Background(),
		&pb.StopCallRequest{CallId: resp.CallId}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cl, err := kgo.NewClient(
		kgo.SeedBrokers(kafkaAddr()),
		kgo.ConsumerGroup("switching-cdr-test-"+uuid.New().String()),
		kgo.ConsumeTopics("cdrs.raw"),
		kgo.ConsumeStartOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)

	for ctx.Err() == nil {
		f := cl.PollRecords(ctx, 100)
		for iter := f.RecordIter(); !iter.Done(); {
			r := iter.Next()
			if string(r.Key) != resp.CallId {
				continue // history from other test runs
			}
			var c mediationpb.CallCdr
			if err := proto.Unmarshal(r.Value, &c); err != nil {
				t.Fatal(err)
			}
			if c.AccountId != "acc-cdr" || c.Destination != "35551234567" ||
				c.ChargedSeconds < 1 || c.EndReason != "normal" {
				t.Fatalf("wrong CDR fields: %+v", &c)
			}
			if c.AnswerState != mediationpb.AnswerState_ANSWERED || c.AnsweredAtMs != answeredAt {
				t.Fatalf("CDR answer = (%s, %d), want (ANSWERED, %d): %+v",
					c.AnswerState, c.AnsweredAtMs, answeredAt, &c)
			}
			cancel()
			return
		}
	}
	t.Fatal("CDR for call never appeared on cdrs.raw")
}

// TestCDRCarriesTerminalOutcome: an explicit stop reason and answer state are
// published on the single terminal CDR.
func TestCDRCarriesTerminalOutcome(t *testing.T) {
	seed(t, "acc-cdr-outcome", 1000, "3555", "1.000000")

	prod, err := kgo.NewClient(kgo.SeedBrokers(kafkaAddr()))
	if err != nil {
		t.Skip("kafka unavailable:", err)
	}
	t.Cleanup(prod.Close)
	ensureTopic(t, prod, "cdrs.raw")

	client := startSwitchingWithCDR(t, chargingAddr(), &kafkaCDRs{topic: "cdrs.raw", prod: prod})
	resp := startCall(t, client, "acc-cdr-outcome", "35551234567")
	if !resp.Allowed {
		t.Fatalf("denied: %+v", resp)
	}
	if _, err := pb.NewSwitchingClient(client).StopCall(context.Background(),
		&pb.StopCallRequest{
			CallId:      resp.CallId,
			Reason:      "busy",
			AnswerState: pb.AnswerState_UNANSWERED,
		}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cl, err := kgo.NewClient(
		kgo.SeedBrokers(kafkaAddr()),
		kgo.ConsumerGroup("switching-cdr-outcome-test-"+uuid.New().String()),
		kgo.ConsumeTopics("cdrs.raw"),
		kgo.ConsumeStartOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)

	for ctx.Err() == nil {
		f := cl.PollRecords(ctx, 100)
		for iter := f.RecordIter(); !iter.Done(); {
			r := iter.Next()
			if string(r.Key) != resp.CallId {
				continue // history from other test runs
			}
			var c mediationpb.CallCdr
			if err := proto.Unmarshal(r.Value, &c); err != nil {
				t.Fatal(err)
			}
			if c.EndReason != "busy" || c.AnswerState != mediationpb.AnswerState_UNANSWERED ||
				c.AnsweredAtMs != 0 {
				t.Fatalf("wrong terminal CDR outcome: %+v", &c)
			}
			cancel()
			return
		}
	}
	t.Fatal("CDR for call never appeared on cdrs.raw")
}

// TestCDRCarriesTrunk: a call resolved through LCR publishes a CDR whose
// trunk_id is the trunk ResolveLcr picked (P4 slice one follow-up).
func TestCDRCarriesTrunk(t *testing.T) {
	seed(t, "acc-cdr-trunk", 1000, "3555", "1.000000")
	rc := routingClientFor(t)
	seedLcr(t, rc, "3555", "trunk-a", 2)

	prod, err := kgo.NewClient(kgo.SeedBrokers(kafkaAddr()))
	if err != nil {
		t.Skip("kafka unavailable:", err)
	}
	t.Cleanup(prod.Close)
	ensureTopic(t, prod, "cdrs.raw")

	client := startSwitchingAll(t, chargingAddr(), &kafkaCDRs{topic: "cdrs.raw", prod: prod}, routingClient{rc}, nil)

	resp := startCall(t, client, "acc-cdr-trunk", "35551234567")
	if !resp.Allowed {
		t.Fatalf("denied: %+v", resp)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := pb.NewSwitchingClient(client).StopCall(context.Background(),
		&pb.StopCallRequest{CallId: resp.CallId}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cl, err := kgo.NewClient(
		kgo.SeedBrokers(kafkaAddr()),
		kgo.ConsumerGroup("switching-cdr-trunk-test-"+uuid.New().String()),
		kgo.ConsumeTopics("cdrs.raw"),
		kgo.ConsumeStartOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)

	for ctx.Err() == nil {
		f := cl.PollRecords(ctx, 100)
		for iter := f.RecordIter(); !iter.Done(); {
			r := iter.Next()
			if string(r.Key) != resp.CallId {
				continue // history from other test runs
			}
			var c mediationpb.CallCdr
			if err := proto.Unmarshal(r.Value, &c); err != nil {
				t.Fatal(err)
			}
			if c.TrunkId != "trunk-a" {
				t.Fatalf("CDR trunk_id %q, want trunk-a: %+v", c.TrunkId, &c)
			}
			cancel()
			return
		}
	}
	t.Fatal("CDR for call never appeared on cdrs.raw")
}

// countingTopicAdmin records create calls so a second ensure can be shown to be
// a no-op against the real broker.
type countingTopicAdmin struct {
	inner   cdrTopicAdmin
	creates int
	created []string
}

func (c *countingTopicAdmin) CreateTopics(ctx context.Context, partitions int32, rf int16, configs map[string]*string, topics ...string) (kadm.CreateTopicResponses, error) {
	c.creates++
	c.created = append(c.created, topics...)
	return c.inner.CreateTopics(ctx, partitions, rf, configs, topics...)
}

func (c *countingTopicAdmin) ListTopics(ctx context.Context, topics ...string) (kadm.TopicDetails, error) {
	return c.inner.ListTopics(ctx, topics...)
}

func (c *countingTopicAdmin) DescribeTopicConfigs(ctx context.Context, topics ...string) (kadm.ResourceConfigs, error) {
	return c.inner.DescribeTopicConfigs(ctx, topics...)
}

func (c *countingTopicAdmin) AlterTopicConfigs(ctx context.Context, configs []kadm.AlterConfig, topics ...string) (kadm.AlterConfigsResponses, error) {
	return c.inner.AlterTopicConfigs(ctx, configs, topics...)
}

// topicRetention reads the effective retention and its config source.
func topicRetention(t *testing.T, ctx context.Context, client *kadm.Client, topic string) (string, kmsg.ConfigSource) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		cfgs, err := client.DescribeTopicConfigs(ctx, topic)
		if err == nil {
			var value string
			var source kmsg.ConfigSource
			_, err = cfgs.On(topic, func(rc *kadm.ResourceConfig) error {
				for _, c := range rc.Configs {
					if c.Key == "retention.ms" {
						value, source = c.MaybeValue(), c.Source
						return nil
					}
				}
				return errors.New("retention.ms not reported")
			})
			if err == nil {
				return value, source
			}
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestEnsureCDRTopicsAppliesRetention: the first ensure creates the topic with
// the 90-day cdr retention; the second is a no-op (no create, config intact).
func TestEnsureCDRTopicsAppliesRetention(t *testing.T) {
	cl, err := kgo.NewClient(kgo.SeedBrokers(kafkaAddr()))
	if err != nil {
		t.Skip("kafka unavailable:", err)
	}
	t.Cleanup(cl.Close)
	client := kadm.NewClient(cl)
	admin := &countingTopicAdmin{inner: client}
	topic := "cdrs.raw-retention-" + uuid.New().String()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	t.Cleanup(func() {
		dctx, dcancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer dcancel()
		if _, err := client.DeleteTopics(dctx, topic); err != nil {
			t.Logf("delete test topic: %v", err)
		}
	})

	if err := ensureCDRTopics(ctx, admin, topic); err != nil {
		t.Fatal(err)
	}
	if admin.creates != 1 || len(admin.created) != 1 || admin.created[0] != topic {
		t.Fatalf("first ensure creates=%d created=%v, want one %q", admin.creates, admin.created, topic)
	}

	assertRetention := func() {
		t.Helper()
		got, source := topicRetention(t, ctx, client, topic)
		if got != cdrTopicRetentionMS || source != kmsg.ConfigSourceDynamicTopicConfig {
			t.Fatalf("retention.ms = %q (source %v), want %q from the dynamic topic override", got, source, cdrTopicRetentionMS)
		}
	}
	assertRetention()

	if err := ensureCDRTopics(ctx, admin, topic); err != nil {
		t.Fatal(err)
	}
	if admin.creates != 1 {
		t.Fatalf("second ensure created %v again", admin.created[1:])
	}
	assertRetention()
}

// TestEnsureCDRTopicsReconcilesExisting: an existing topic with a different
// retention is aligned, unless RETENTION_KAFKA_HOLD pauses native retention.
func TestEnsureCDRTopicsReconcilesExisting(t *testing.T) {
	cl, err := kgo.NewClient(kgo.SeedBrokers(kafkaAddr()))
	if err != nil {
		t.Skip("kafka unavailable:", err)
	}
	t.Cleanup(cl.Close)
	client := kadm.NewClient(cl)
	admin := &countingTopicAdmin{inner: client}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	create := func(retention string) string {
		t.Helper()
		topic := "cdrs.raw-reconcile-" + uuid.New().String()
		created, err := client.CreateTopics(ctx, 1, 1, map[string]*string{"retention.ms": &retention}, topic)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range created.Sorted() {
			if c.Err != nil {
				t.Fatal(c.Err)
			}
		}
		t.Cleanup(func() {
			dctx, dcancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer dcancel()
			if _, err := client.DeleteTopics(dctx, topic); err != nil {
				t.Logf("delete test topic: %v", err)
			}
		})
		return topic
	}

	reconciled := create("123456")
	if err := ensureCDRTopics(ctx, admin, reconciled); err != nil {
		t.Fatal(err)
	}
	if got, source := topicRetention(t, ctx, client, reconciled); got != cdrTopicRetentionMS || source != kmsg.ConfigSourceDynamicTopicConfig {
		t.Fatalf("reconciled retention.ms = %q (source %v), want %q", got, source, cdrTopicRetentionMS)
	}

	t.Setenv(cdrRetentionHoldEnv, "true")
	held := create("123456")
	if err := ensureCDRTopics(ctx, admin, held); err != nil {
		t.Fatal(err)
	}
	if got, _ := topicRetention(t, ctx, client, held); got != "123456" {
		t.Fatalf("held retention.ms = %q, want 123456 untouched", got)
	}
}

// failingTopicAdmin makes ListTopics fail like an unreachable broker.
type failingTopicAdmin struct{ cdrTopicAdmin }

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
