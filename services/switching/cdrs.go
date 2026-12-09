package main

import (
	"context"
	"time"

	"google.golang.org/protobuf/proto"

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
