package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"testing"
	"time"

	kgo "github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	"omnifoni/observability"
)

func TestIngesterMasksRecipientEmailInTerminalLog(t *testing.T) {
	resetOutbox(t)
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	var buf bytes.Buffer
	slog.SetDefault(slog.New(observability.NewHandler(slog.NewJSONHandler(&buf, nil), "notifications")))

	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	ev := validEvent(now)
	exp := now.Add(-time.Hour).UnixMilli()
	ev.ExpiresAtMs = exp
	ev.ArtifactUrl = "http://localhost:50062/scheduled-reports/s1/artifacts/a1/download?exp=" + strconv.FormatInt(exp, 10) + "&sig=abc"
	b, err := proto.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	if err := NewIngester(testStore, nil).Handle(context.Background(), &kgo.Record{Value: b}); err != nil {
		t.Fatal(err)
	}

	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("decode log %q: %v", buf.String(), err)
	}
	if got["email"] != observability.Mask(ev.RecipientEmail) {
		t.Fatalf("email = %v, want %q", got["email"], observability.Mask(ev.RecipientEmail))
	}
	if got["recipient"] != nil {
		t.Fatalf("unredacted recipient attr: %v", got["recipient"])
	}
	if bytes.Contains(buf.Bytes(), []byte(ev.RecipientEmail)) {
		t.Fatalf("log leaked recipient email: %q", buf.String())
	}
}

type fakeSenderResolver struct {
	from, replyTo string
	err           error
}

func (f fakeSenderResolver) ResolveSender(context.Context, string) (string, string, error) {
	return f.from, f.replyTo, f.err
}

func TestIngesterUsesTenantSenderProfile(t *testing.T) {
	resetOutbox(t)
	now := time.Now().UTC()
	b, err := proto.Marshal(validEvent(now))
	if err != nil {
		t.Fatal(err)
	}
	ing := NewIngester(testStore, fakeSenderResolver{
		from: "tenant@example.test", replyTo: "reply@example.test"})
	if err := ing.Handle(context.Background(), &kgo.Record{Value: b}); err != nil {
		t.Fatal(err)
	}
	ev := validEvent(now)
	var from, reply string
	if err := testStore.pool.QueryRow(context.Background(),
		`SELECT from_address, reply_to FROM outbox WHERE dedupe_key = $1`,
		dedupeKey(ev.ArtifactId, ev.RecipientEmail)).Scan(&from, &reply); err != nil {
		t.Fatal(err)
	}
	if from != "tenant@example.test" || reply != "reply@example.test" {
		t.Fatalf("sender = %q/%q", from, reply)
	}

	// A failing lookup falls back to the service default instead of dropping
	// the notification.
	resetOutbox(t)
	ing = NewIngester(testStore, fakeSenderResolver{err: &SenderProfileError{Status: http.StatusUnauthorized}})
	if err := ing.Handle(context.Background(), &kgo.Record{Value: b}); err != nil {
		t.Fatal(err)
	}
	if err := testStore.pool.QueryRow(context.Background(),
		`SELECT from_address FROM outbox WHERE dedupe_key = $1`,
		dedupeKey(ev.ArtifactId, ev.RecipientEmail)).Scan(&from); err != nil {
		t.Fatal(err)
	}
	if from != "" {
		t.Fatalf("fallback sender = %q, want empty", from)
	}
}
