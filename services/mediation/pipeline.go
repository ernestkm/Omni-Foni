package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	kgo "github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	pb "omnifoni/mediation/gen/mediationpb"
	"omnifoni/observability"
)

// Processor turns raw CDR records into normalized ones: decode, validate,
// dedup via the ledger, produce. Rejected records go to the dead-letter topic
// with a reason header; nothing is ever dropped silently.
type Processor struct {
	pool       *pgxpool.Pool
	prod       *kgo.Client
	normalized string
	rejected   string
}

func NewProcessor(pool *pgxpool.Pool, cl *kgo.Client, normalized, rejected string) *Processor {
	return &Processor{pool: pool, prod: cl, normalized: normalized, rejected: rejected}
}

// Handle processes one raw record. Errors mean "don't commit past me"; the
// caller retries. At-least-once: a crash between produce and the published
// flag can re-produce once; downstream dedup by call_id handles it.
func (p *Processor) Handle(ctx context.Context, rec *kgo.Record) error {
	c := &pb.CallCdr{}
	if err := proto.Unmarshal(rec.Value, c); err != nil {
		return p.reject(ctx, rec, "decode_error", err)
	}
	ctx = observability.ExtractKafka(ctx, rec)
	ctx, span := observability.ConsumerSpan(ctx, "mediation.process", c.GetCallId())
	defer span.End()
	if reason := Validate(c); reason != "" {
		return p.reject(ctx, rec, reason, nil)
	}
	return p.publish(ctx, rec, c)
}

func (p *Processor) reject(ctx context.Context, rec *kgo.Record, reason string, cause error) error {
	if cause != nil {
		slog.ErrorContext(ctx, "cdr rejected", "reason", reason, "err", cause)
	} else {
		slog.ErrorContext(ctx, "cdr rejected", "reason", reason)
	}
	return p.produce(ctx, p.rejected, rec.Key, rec.Value, reason)
}

func (p *Processor) publish(ctx context.Context, rec *kgo.Record, c *pb.CallCdr) error {
	// ON CONFLICT without a target covers both identities: the call id and,
	// for mobile xDRs, the carrier's event id.
	tag, err := p.pool.Exec(ctx,
		`INSERT INTO cdrs (call_id, carrier_event_id) VALUES ($1, NULLIF($2, ''))
		 ON CONFLICT DO NOTHING`, c.GetCallId(), c.GetCarrierEventId())
	if err != nil {
		return err
	}
	published := false
	if tag.RowsAffected() == 0 {
		if err := p.pool.QueryRow(ctx,
			`SELECT published FROM cdrs WHERE call_id = $1 OR ($2 <> '' AND carrier_event_id = $2) LIMIT 1`,
			c.GetCallId(), c.GetCarrierEventId()).Scan(&published); err != nil {
			return err
		}
	}
	if published {
		return nil
	}
	if err := p.produce(ctx, p.normalized, rec.Key, rec.Value, ""); err != nil {
		return err
	}
	_, err = p.pool.Exec(ctx,
		`UPDATE cdrs SET published = true WHERE call_id = $1 OR ($2 <> '' AND carrier_event_id = $2)`,
		c.GetCallId(), c.GetCarrierEventId())
	return err
}

func (p *Processor) produce(ctx context.Context, topic string, key, value []byte, reason string) error {
	r := &kgo.Record{Topic: topic, Key: key, Value: value}
	if reason != "" {
		r.Headers = []kgo.RecordHeader{{Key: "reason", Value: []byte(reason)}}
	}
	observability.InjectKafka(ctx, r)
	return p.prod.ProduceSync(ctx, r).FirstErr()
}

// cdrTopicRetentionMS is the cdr data class retention (90 days), enforced by
// the broker itself instead of a Go pruner.
const cdrTopicRetentionMS = "7776000000"

// cdrRetentionHoldEnv pauses native Kafka retention while a legal hold is
// active; the runbook documents setting and clearing it.
const cdrRetentionHoldEnv = "RETENTION_KAFKA_HOLD"

func kafkaRetentionHeld() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(cdrRetentionHoldEnv))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// topicAdmin is the kadm subset the retention ensure needs.
type topicAdmin interface {
	CreateTopics(context.Context, int32, int16, map[string]*string, ...string) (kadm.CreateTopicResponses, error)
	ListTopics(context.Context, ...string) (kadm.TopicDetails, error)
	DescribeTopicConfigs(context.Context, ...string) (kadm.ResourceConfigs, error)
	AlterTopicConfigs(context.Context, []kadm.AlterConfig, ...string) (kadm.AlterConfigsResponses, error)
}

// ensureCDRTopics creates missing cdr topics with the cdr retention override
// and reconciles an existing topic's retention unless the operator paused it
// for a legal hold. A racing TopicAlreadyExists is not an error.
func ensureCDRTopics(ctx context.Context, admin topicAdmin, topics ...string) error {
	if len(topics) == 0 {
		return nil
	}
	details, err := admin.ListTopics(ctx, topics...)
	if err != nil {
		return err
	}
	var missing []string
	for _, topic := range topics {
		if d, ok := details[topic]; ok && d.Err == nil {
			continue
		}
		missing = append(missing, topic)
	}
	if len(missing) > 0 {
		retention := cdrTopicRetentionMS
		// -1/-1 inherits the broker's default partitions and replication.
		created, err := admin.CreateTopics(ctx, -1, -1, map[string]*string{"retention.ms": &retention}, missing...)
		if err != nil {
			return err
		}
		for _, c := range created.Sorted() {
			if c.Err != nil && !errors.Is(c.Err, kerr.TopicAlreadyExists) {
				return fmt.Errorf("ensure topic %s: %w", c.Topic, c.Err)
			}
		}
	}
	// Wait for metadata propagation so a following ensure (another service at
	// boot, or a rerun) sees the topics instead of racing TopicAlreadyExists.
	for {
		details, err := admin.ListTopics(ctx, topics...)
		if err != nil {
			return err
		}
		ready := true
		for _, topic := range topics {
			if d, ok := details[topic]; !ok || d.Err != nil {
				ready = false
				break
			}
		}
		if ready {
			return reconcileCDRRetention(ctx, admin, topics)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("cdr topics not ready: %w", ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// reconcileCDRRetention aligns existing cdr topics with the 90-day retention.
// It is skipped entirely while RETENTION_KAFKA_HOLD pauses native retention.
func reconcileCDRRetention(ctx context.Context, admin topicAdmin, topics []string) error {
	if len(topics) == 0 {
		return nil
	}
	if kafkaRetentionHeld() {
		slog.Info("cdr topic retention held", "topics", len(topics))
		return nil
	}
	cfgs, err := admin.DescribeTopicConfigs(ctx, topics...)
	if err != nil {
		return err
	}
	for _, topic := range topics {
		var old string
		if _, err := cfgs.On(topic, func(rc *kadm.ResourceConfig) error {
			for _, c := range rc.Configs {
				if c.Key == "retention.ms" {
					old = c.MaybeValue()
					return nil
				}
			}
			return nil
		}); err != nil {
			return fmt.Errorf("describe topic %s: %w", topic, err)
		}
		if old == cdrTopicRetentionMS {
			continue
		}
		retention := cdrTopicRetentionMS
		resps, err := admin.AlterTopicConfigs(ctx,
			[]kadm.AlterConfig{{Op: kadm.SetConfig, Name: "retention.ms", Value: &retention}}, topic)
		if err != nil {
			return err
		}
		if _, err := resps.On(topic, nil); err != nil {
			return fmt.Errorf("alter topic %s: %w", topic, err)
		}
		slog.Info("cdr topic retention reconciled", "topic", topic, "old", old, "new", cdrTopicRetentionMS)
	}
	return nil
}

// ensureCDRTopicsAtBoot wires the ensure to a client.
func ensureCDRTopicsAtBoot(ctx context.Context, cl *kgo.Client, topics ...string) {
	ensureCDRTopicsBestEffort(ctx, kadm.NewClient(cl), topics...)
}

// ensureCDRTopicsBestEffort never fails boot: an unreachable Kafka is logged
// and the service starts as before.
func ensureCDRTopicsBestEffort(ctx context.Context, admin topicAdmin, topics ...string) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := ensureCDRTopics(ctx, admin, topics...); err != nil {
		slog.Warn("cdr topic retention not ensured", "err", err)
	}
}
