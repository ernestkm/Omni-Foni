package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	kgo "github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/grpc"

	cataloguepb "omnifoni/catalogue/gen/cataloguepb"
)

// BackfillOptions comes from the environment. A set From means the process
// runs one backfill and exits instead of serving.
type BackfillOptions struct {
	From  time.Time
	To    time.Time // zero means no upper bound
	Limit int       // zero means no limit
}

func backfillOptions(getenv func(string) string) (BackfillOptions, bool, error) {
	var opts BackfillOptions
	raw := strings.TrimSpace(getenv("REPORTS_BACKFILL_FROM"))
	if raw == "" {
		return opts, false, nil
	}
	from, err := parseBackfillTime(raw)
	if err != nil {
		return opts, false, fmt.Errorf("REPORTS_BACKFILL_FROM: %w", err)
	}
	opts.From = from
	if raw := strings.TrimSpace(getenv("REPORTS_BACKFILL_TO")); raw != "" {
		to, err := parseBackfillTime(raw)
		if err != nil {
			return opts, false, fmt.Errorf("REPORTS_BACKFILL_TO: %w", err)
		}
		if !to.After(from) {
			return opts, false, fmt.Errorf("REPORTS_BACKFILL_TO must be after REPORTS_BACKFILL_FROM")
		}
		opts.To = to
	}
	if raw := strings.TrimSpace(getenv("REPORTS_BACKFILL_LIMIT")); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 0 {
			return opts, false, fmt.Errorf("REPORTS_BACKFILL_LIMIT must be a non-negative integer, got %q", raw)
		}
		opts.Limit = limit
	}
	return opts, true, nil
}

func parseBackfillTime(raw string) (time.Time, error) {
	if day, err := time.Parse("2006-01-02", raw); err == nil {
		return day.UTC(), nil
	}
	return time.Parse(time.RFC3339, raw)
}

// inWindow reports whether a record's Kafka timestamp belongs to the window.
// The window is by publish time, so a call that started before From but was
// published inside it is included.
func inWindow(ts time.Time, opts BackfillOptions) bool {
	if ts.Before(opts.From) {
		return false
	}
	return opts.To.IsZero() || ts.Before(opts.To)
}

type backfillStats struct {
	Seen     int
	InWindow int
	Ingested int
	Failed   int
}

func (s backfillStats) String() string {
	return fmt.Sprintf("seen=%d in_window=%d ingested=%d failed=%d",
		s.Seen, s.InWindow, s.Ingested, s.Failed)
}

// RunBackfillMode opens a group-less consumer, re-ingests the window and logs
// the counts. It is the whole process in backfill mode.
func RunBackfillMode(ctx context.Context, brokers []string, topic string, store *Store, catConn *grpc.ClientConn, opts BackfillOptions) {
	cl, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AfterMilli(opts.From.UnixMilli())),
	)
	if err != nil {
		slog.Error("kafka consumer", "err", err)
		os.Exit(1)
	}
	defer cl.Close()
	stats := RunBackfill(ctx, cl, NewIngester(store, cataloguepb.NewCatalogueClient(catConn)), opts)
	slog.Info("backfill finished", "from", opts.From, "to", opts.To, "limit", opts.Limit, "stats", stats.String())
}

// backfillIdleTimeout ends a backfill once a poll returns nothing for this
// long: PollRecords blocks while caught up instead of returning an empty batch.
const backfillIdleTimeout = 5 * time.Second

// RunBackfill reads from the seeked position to the end of the topic,
// re-ingesting records whose Kafka timestamp falls in the window. Ingestion is
// idempotent (ReplacingMergeTree keyed by call id), so a rerun is safe.
func RunBackfill(ctx context.Context, cl *kgo.Client, h Handler, opts BackfillOptions) backfillStats {
	var stats backfillStats
	for ctx.Err() == nil {
		if opts.Limit > 0 && stats.InWindow >= opts.Limit {
			break
		}
		pollCtx, cancel := context.WithTimeout(ctx, backfillIdleTimeout)
		fetches := cl.PollFetches(pollCtx)
		cancel()
		if fetches.IsClientClosed() {
			break
		}
		fetches.EachError(func(topic string, partition int32, err error) {
			if errors.Is(err, context.DeadlineExceeded) {
				return
			}
			slog.ErrorContext(ctx, "kafka fetch", "topic", topic, "partition", partition, "err", err)
		})
		records := fetches.Records()
		if len(records) == 0 {
			// An idle poll means the consumer reached the end of the topic.
			break
		}
		for _, rec := range records {
			if opts.Limit > 0 && stats.InWindow >= opts.Limit {
				return stats
			}
			stats.Seen++
			if !inWindow(rec.Timestamp, opts) {
				continue
			}
			stats.InWindow++
			if err := h.Handle(ctx, rec); err != nil {
				stats.Failed++
				slog.ErrorContext(ctx, "backfill record failed",
					"partition", rec.Partition, "offset", rec.Offset, "err", err)
				continue
			}
			stats.Ingested++
		}
	}
	return stats
}
