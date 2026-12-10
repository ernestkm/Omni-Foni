package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	kgo "github.com/twmb/franz-go/pkg/kgo"

	mediationpb "omnifoni/mediation/gen/mediationpb"
	"omnifoni/observability"
	pb "omnifoni/switching/gen/switchingpb"
)

// buildCDR derives the final call detail record from one locked call snapshot.
func buildCDR(c *call, endReason string, chargedSeconds int64, endedAt time.Time) *mediationpb.CallCdr {
	c.mu.Lock()
	id, accountID, destination, cli := c.id, c.accountID, c.destination, c.cli
	start, trunkID := c.start, c.trunkID
	answerState, answeredAt := c.answerState, c.answeredAt
	if c.stopping {
		endReason = c.terminalReason
		answerState = c.terminalState
	}
	c.mu.Unlock()

	var answeredAtMs int64
	if answerState == pb.AnswerState_ANSWERED && !answeredAt.IsZero() {
		answeredAtMs = answeredAt.UnixMilli()
	}
	return &mediationpb.CallCdr{
		CallId:         id,
		AccountId:      accountID,
		Destination:    destination,
		Cli:            cli,
		StartedAtMs:    start.UnixMilli(),
		EndedAtMs:      endedAt.UnixMilli(),
		ChargedSeconds: chargedSeconds,
		EndReason:      endReason,
		TrunkId:        trunkID,
		AnswerState:    mediationpb.AnswerState(answerState),
		AnsweredAtMs:   answeredAtMs,
	}
}

// kafkaCDRs publishes finished-call CDRs to the raw topic.
type kafkaCDRs struct {
	topic string
	prod  *kgo.Client
}

func (k *kafkaCDRs) PublishCDR(ctx context.Context, c *mediationpb.CallCdr) error {
	v, err := proto.Marshal(c)
	if err != nil {
		return err
	}
	rec := &kgo.Record{Topic: k.topic, Key: []byte(c.GetCallId()), Value: v}
	observability.InjectKafka(ctx, rec)
	return k.prod.ProduceSync(ctx, rec).FirstErr()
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

// cdrTopicAdmin is the kadm subset the retention ensure needs.
type cdrTopicAdmin interface {
	CreateTopics(context.Context, int32, int16, map[string]*string, ...string) (kadm.CreateTopicResponses, error)
	ListTopics(context.Context, ...string) (kadm.TopicDetails, error)
	DescribeTopicConfigs(context.Context, ...string) (kadm.ResourceConfigs, error)
	AlterTopicConfigs(context.Context, []kadm.AlterConfig, ...string) (kadm.AlterConfigsResponses, error)
}

// ensureCDRTopics creates missing cdr topics with the cdr retention override
// and reconciles an existing topic's retention unless the operator paused it
// for a legal hold. A racing TopicAlreadyExists is not an error.
func ensureCDRTopics(ctx context.Context, admin cdrTopicAdmin, topics ...string) error {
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
func reconcileCDRRetention(ctx context.Context, admin cdrTopicAdmin, topics []string) error {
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

// ensureCDRTopicsAtBoot wires the ensure to a producer client.
func ensureCDRTopicsAtBoot(ctx context.Context, cl *kgo.Client, topics ...string) {
	ensureCDRTopicsBestEffort(ctx, kadm.NewClient(cl), topics...)
}

// ensureCDRTopicsBestEffort never fails boot: an unreachable Kafka is logged
// and the service starts as before.
func ensureCDRTopicsBestEffort(ctx context.Context, admin cdrTopicAdmin, topics ...string) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := ensureCDRTopics(ctx, admin, topics...); err != nil {
		slog.Warn("cdr topic retention not ensured", "err", err)
	}
}
