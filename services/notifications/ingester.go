package main

import (
	"context"
	"log/slog"
	"time"

	kgo "github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	schedulingpb "omnifoni/notifications/gen/schedulingpb"
	"omnifoni/observability"
)

// SenderResolver resolves a tenant's outbound sender identity. Empty strings
// mean "no profile", and the caller falls back to the service default.
type SenderResolver interface {
	ResolveSender(ctx context.Context, tenantID string) (from, replyTo string, err error)
}

type Ingester struct {
	store    *Store
	resolver SenderResolver
}

func NewIngester(store *Store, resolver SenderResolver) *Ingester {
	return &Ingester{store: store, resolver: resolver}
}

func (i *Ingester) Handle(ctx context.Context, rec *kgo.Record) error {
	var ev schedulingpb.ReportReadyEvent
	if err := proto.Unmarshal(rec.Value, &ev); err != nil {
		slog.ErrorContext(ctx, "report.ready decode failed", "err", err)
		return nil
	}
	ctx = observability.ExtractKafka(ctx, rec)
	ctx, span := observability.ConsumerSpan(ctx, "notifications.consume_report_ready", ev.GetArtifactId())
	defer span.End()
	n := notificationFromEvent(&ev, time.Now().UTC())
	if i.resolver != nil && ev.GetTenantId() != "" && n.Status == "pending" {
		from, replyTo, err := i.resolver.ResolveSender(ctx, ev.GetTenantId())
		if err != nil {
			slog.WarnContext(ctx, "sender profile lookup failed, using the default",
				"tenant_id", ev.GetTenantId(), "err", err)
		} else {
			n.FromAddress, n.ReplyTo = from, replyTo
		}
	}
	if _, _, err := i.store.Enqueue(ctx, n); err != nil {
		span.RecordError(err)
		return err
	}
	if n.Status == "failed" {
		slog.WarnContext(ctx, "report.ready terminal validation failure",
			"artifact_id", ev.GetArtifactId(), "email", ev.GetRecipientEmail(), "reason", n.LastError)
	}
	return nil
}
