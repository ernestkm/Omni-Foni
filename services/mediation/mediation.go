package main

import (
	"context"
	"embed"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	kgo "github.com/twmb/franz-go/pkg/kgo"

	"omnifoni/dbmigrate"
	pb "omnifoni/mediation/gen/mediationpb"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Migrate applies pending migrations. Idempotent, safe to run at boot.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	return dbmigrate.Run(ctx, pool, migrationsFS, "migrations")
}

// Validate returns "" for a valid CDR, else its rejection reason.
func Validate(c *pb.CallCdr) string {
	switch {
	case c.GetCallId() == "":
		return "missing_call_id"
	case c.GetAccountId() == "":
		return "missing_account_id"
	case c.GetChargedSeconds() < 0:
		return "negative_charged_seconds"
	case !validReason(c.GetEndReason()):
		return "unknown_end_reason"
	}
	if reason := validateAnswer(c); reason != "" {
		return reason
	}
	return validateMobile(c)
}

// validateMobile enforces the mobile xDR invariants. Legacy voice CDRs carry
// no service_type and skip the type-specific checks.
func validateMobile(c *pb.CallCdr) string {
	switch c.GetServiceType() {
	case "", "voice":
	case "sms":
		if c.GetSmsCount() <= 0 {
			return "missing_sms_count"
		}
	case "data", "fttx":
		if c.GetBytesUp() < 0 || c.GetBytesDown() < 0 {
			return "negative_bytes"
		}
		if c.GetBytesUp()+c.GetBytesDown() == 0 {
			return "missing_data_volume"
		}
	default:
		return "unknown_service_type"
	}
	if c.GetCarrierEventId() != "" && c.GetMsisdn() == "" {
		return "missing_msisdn"
	}
	return ""
}

// validReason accepts every terminal reason Switching can publish. The first
// three predate the answer-state fields; the rest came with them.
func validReason(r string) bool {
	switch r {
	case "normal", "balance_exhausted", "ocs_unavailable", "cancelled", "no_answer", "busy", "failed":
		return true
	}
	return false
}

// validateAnswer enforces the shared answer-state invariants: a known enum,
// a positive timestamp only for answered calls, and a timestamp inside the
// call window. Protobuf zero decodes old CDRs as unknown.
func validateAnswer(c *pb.CallCdr) string {
	at := c.GetAnsweredAtMs()
	switch c.GetAnswerState() {
	case pb.AnswerState_ANSWER_UNKNOWN, pb.AnswerState_UNANSWERED:
		if at != 0 {
			return "unexpected_answered_at"
		}
	case pb.AnswerState_ANSWERED:
		if at <= 0 {
			return "missing_answered_at"
		}
		if at < c.GetStartedAtMs() || at > c.GetEndedAtMs() {
			return "answered_at_out_of_range"
		}
	default:
		return "unknown_answer_state"
	}
	return ""
}

// Run consumes cdrs.raw in small batches, handling records sequentially. A
// failed record is retried in-process with backoff; offsets are committed
// only after every record of the batch was handled. Keys pin a call to one
// partition, so this is serial per call.
func Run(ctx context.Context, cl *kgo.Client, p *Processor) {
	for {
		fetches := cl.PollRecords(ctx, 100)
		fetches.EachError(func(topic string, partition int32, err error) {
			slog.ErrorContext(ctx, "kafka fetch", "topic", topic, "partition", partition, "err", err)
		})
		lasts := map[string]*kgo.Record{}
		for iter := fetches.RecordIter(); !iter.Done(); {
			rec := iter.Next()
			for {
				err := p.Handle(ctx, rec)
				if err == nil {
					break
				}
				if ctx.Err() != nil {
					return
				}
				slog.ErrorContext(ctx, "handle failed, retrying", "err", err)
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
				}
			}
			lasts[rec.Topic+"/"+strconv.Itoa(int(rec.Partition))] = rec
		}
		if ctx.Err() != nil {
			return
		}
		var toCommit []*kgo.Record
		for _, rec := range lasts {
			toCommit = append(toCommit, rec)
		}
		if len(toCommit) > 0 {
			if err := cl.CommitRecords(ctx, toCommit...); err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "commit failed", "err", err)
			}
		}
	}
}
