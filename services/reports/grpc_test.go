package main

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "omnifoni/reports/gen/reportspb"
)

func TestListCdrsValidation(t *testing.T) {
	srv := &reportsServer{store: store}
	ctx := context.Background()

	if _, err := srv.ListCdrs(ctx, &pb.ListCdrsRequest{Filter: &pb.CdrFilter{}}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("missing bounds err = %v, want InvalidArgument", err)
	}
	if _, err := srv.ListCdrs(ctx, &pb.ListCdrsRequest{Filter: &pb.CdrFilter{From: "nope", To: "2026-11-12"}}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bad from err = %v, want InvalidArgument", err)
	}
	if _, err := srv.ListCdrs(ctx, &pb.ListCdrsRequest{Filter: &pb.CdrFilter{From: "2026-11-13", To: "2026-11-12"}}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty range err = %v, want InvalidArgument", err)
	}
	good := &pb.CdrFilter{From: "2026-11-12", To: "2026-11-13"}
	if _, err := srv.ListCdrs(ctx, &pb.ListCdrsRequest{Filter: good, Cursor: "!!!"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bad cursor err = %v, want InvalidArgument", err)
	}
}

func TestListCdrsPaginationAndFields(t *testing.T) {
	reset(t)
	start := time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)
	seed(t,
		testRow("p1", "a1", "27820001", "trunk-1", "normal", start.Add(1*time.Minute), 60, 10),
		testRow("p2", "a1", "27820002", "trunk-1", "normal", start.Add(2*time.Minute), 60, 20),
		testRow("p3", "a1", "27820003", "trunk-1", "normal", start.Add(3*time.Minute), 60, 30),
	)
	srv := &reportsServer{store: store}
	filter := &pb.CdrFilter{AccountIds: []string{"a1"}, From: "2026-11-12", To: "2026-11-13"}

	page1, err := srv.ListCdrs(context.Background(), &pb.ListCdrsRequest{Filter: filter, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page1.GetCdrs()) != 2 || page1.GetCdrs()[0].GetCallId() != "p3" || page1.GetNextCursor() == "" {
		t.Fatalf("page1 = %+v", page1)
	}
	if page1.GetCdrs()[0].GetStartedAtMs() != start.Add(3*time.Minute).UnixMilli() ||
		page1.GetCdrs()[0].GetRatePerSec() != "0.012345" {
		t.Fatalf("page1 row = %+v", page1.GetCdrs()[0])
	}

	page2, err := srv.ListCdrs(context.Background(), &pb.ListCdrsRequest{Filter: filter, Limit: 2, Cursor: page1.GetNextCursor()})
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.GetCdrs()) != 1 || page2.GetCdrs()[0].GetCallId() != "p1" || page2.GetNextCursor() != "" {
		t.Fatalf("page2 = %+v", page2)
	}
}

func TestListCdrsClampsLimit(t *testing.T) {
	reset(t)
	srv := &reportsServer{store: store}
	resp, err := srv.ListCdrs(context.Background(), &pb.ListCdrsRequest{
		Filter: &pb.CdrFilter{From: "2026-11-12", To: "2026-11-13"}, Limit: 5000})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.GetCdrs()) != 0 {
		t.Fatalf("rows = %d, want 0", len(resp.GetCdrs()))
	}
}

func TestListCdrsAnswerFields(t *testing.T) {
	reset(t)
	start := time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)

	ans := testRow("ans1", "a1", "27820001", "trunk-1", "normal", start.Add(3*time.Minute), 60, 10)
	ans.AnswerState = answerAnswered
	ans.AnsweredAt = start.Add(3 * time.Minute).Add(5 * time.Second)
	unans := testRow("unans1", "a1", "27820002", "trunk-1", "no_answer", start.Add(2*time.Minute), 20, 0)
	unans.AnswerState = answerUnanswered
	unk := testRow("unk1", "a1", "27820003", "trunk-1", "normal", start.Add(1*time.Minute), 60, 5)
	seed(t, ans, unans, unk)

	srv := &reportsServer{store: store}
	resp, err := srv.ListCdrs(context.Background(), &pb.ListCdrsRequest{
		Filter: &pb.CdrFilter{AccountIds: []string{"a1"}, From: "2026-11-12", To: "2026-11-13"},
	})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]*pb.Cdr{}
	for _, c := range resp.GetCdrs() {
		byID[c.GetCallId()] = c
	}

	a := byID["ans1"]
	if a.GetAnswerState() != "answered" || a.GetAnsweredAtMs() != ans.AnsweredAt.UnixMilli() ||
		a.GetPddMs() != 5000 || a.GetAcdSeconds() != 55 {
		t.Fatalf("answered = %+v, want pdd 5000 acd 55", a)
	}
	u := byID["unans1"]
	if u.GetAnswerState() != "unanswered" || u.GetAnsweredAtMs() != 0 ||
		u.PddMs != nil || u.AcdSeconds != nil {
		t.Fatalf("unanswered = %+v, want null timings", u)
	}
	k := byID["unk1"]
	if k.GetAnswerState() != "unknown" || k.GetAnsweredAtMs() != 0 ||
		k.PddMs != nil || k.AcdSeconds != nil {
		t.Fatalf("unknown = %+v, want null timings", k)
	}
}

func TestListCdrsSubSecondAcdFloors(t *testing.T) {
	reset(t)
	start := time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)
	r := testRow("sub1", "a1", "27820001", "trunk-1", "normal", start, 1, 1)
	r.AnswerState = answerAnswered
	r.AnsweredAt = start.Add(200 * time.Millisecond)
	r.EndedAt = start.Add(1200 * time.Millisecond)
	seed(t, r)

	srv := &reportsServer{store: store}
	resp, err := srv.ListCdrs(context.Background(), &pb.ListCdrsRequest{
		Filter: &pb.CdrFilter{AccountIds: []string{"a1"}, From: "2026-11-12", To: "2026-11-13"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.GetCdrs()) != 1 {
		t.Fatalf("cdrs = %d, want 1", len(resp.GetCdrs()))
	}
	c := resp.GetCdrs()[0]
	if c.GetPddMs() != 200 || c.GetAcdSeconds() != 1 { // floor(1000ms / 1000)
		t.Fatalf("pdd/acd = %d/%d, want 200/1", c.GetPddMs(), c.GetAcdSeconds())
	}
}

func TestSummarize(t *testing.T) {
	reset(t)
	day1 := time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)
	day2 := day1.Add(24 * time.Hour)
	seed(t,
		testRow("s1", "a1", "27820001", "trunk-1", "normal", day1, 60, 10),
		testRow("s2", "a1", "3555999", "trunk-2", "normal", day1, 30, 5),
		testRow("s3", "a2", "27820001", "trunk-1", "normal", day2, 60, 7),
	)
	srv := &reportsServer{store: store}
	resp, err := srv.Summarize(context.Background(), &pb.SummarizeRequest{
		Filter:  &pb.CdrFilter{From: "2026-11-12", To: "2026-11-14"},
		GroupBy: pb.GroupBy_DAY,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.GetRows()) != 2 || resp.GetRows()[0].GetKey() != "2026-11-12" {
		t.Fatalf("rows = %+v", resp.GetRows())
	}
	if got := resp.GetTotals(); got.GetCalls() != 3 || got.GetSeconds() != 150 || got.GetAmountMinor() != 22 {
		t.Fatalf("totals = %+v", got)
	}
	if _, err := srv.Summarize(context.Background(), &pb.SummarizeRequest{
		Filter: &pb.CdrFilter{From: "2026-11-12", To: "2026-11-14"}}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("unspecified group err = %v, want InvalidArgument", err)
	}
}

func TestSummarizePrefixLen(t *testing.T) {
	reset(t)
	day := time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)
	seed(t,
		testRow("s1", "a1", "27820001", "trunk-1", "normal", day, 60, 10),
		testRow("s2", "a1", "3555999", "trunk-1", "normal", day, 30, 5),
	)
	srv := &reportsServer{store: store}
	filter := &pb.CdrFilter{From: "2026-11-12", To: "2026-11-13"}

	def, err := srv.Summarize(context.Background(), &pb.SummarizeRequest{
		Filter: filter, GroupBy: pb.GroupBy_PREFIX})
	if err != nil {
		t.Fatal(err)
	}
	if len(def.GetRows()) != 2 || def.GetRows()[0].GetKey() != "278" {
		t.Fatalf("default prefix = %+v", def.GetRows())
	}

	two, err := srv.Summarize(context.Background(), &pb.SummarizeRequest{
		Filter: filter, GroupBy: pb.GroupBy_PREFIX, PrefixLen: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(two.GetRows()) != 2 || two.GetRows()[0].GetKey() != "27" {
		t.Fatalf("prefix_len 2 = %+v", two.GetRows())
	}

	for _, n := range []int32{-1, 16} {
		if _, err := srv.Summarize(context.Background(), &pb.SummarizeRequest{
			Filter: filter, GroupBy: pb.GroupBy_PREFIX, PrefixLen: n}); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("prefix_len %d err = %v, want InvalidArgument", n, err)
		}
	}
}

func TestGetCallQualityValidation(t *testing.T) {
	srv := &reportsServer{store: store}
	ctx := context.Background()
	good := &pb.CdrFilter{From: "2026-11-12", To: "2026-11-13"}

	if _, err := srv.GetCallQuality(ctx, &pb.GetCallQualityRequest{}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("missing filter err = %v, want InvalidArgument", err)
	}
	if _, err := srv.GetCallQuality(ctx, &pb.GetCallQualityRequest{
		Filter: &pb.CdrFilter{From: "nope", To: "2026-11-13"}}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bad from err = %v, want InvalidArgument", err)
	}
	if _, err := srv.GetCallQuality(ctx, &pb.GetCallQualityRequest{
		Filter: &pb.CdrFilter{From: "2026-11-13", To: "2026-11-12"}}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("empty range err = %v, want InvalidArgument", err)
	}
	if _, err := srv.GetCallQuality(ctx, &pb.GetCallQualityRequest{
		Filter: good}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("unspecified group err = %v, want InvalidArgument", err)
	}
	for _, n := range []int32{-1, 16} {
		if _, err := srv.GetCallQuality(ctx, &pb.GetCallQualityRequest{
			Filter: good, GroupBy: pb.GroupBy_PREFIX, PrefixLen: n}); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("prefix_len %d err = %v, want InvalidArgument", n, err)
		}
	}
	if _, err := srv.GetCallQuality(ctx, &pb.GetCallQualityRequest{
		Filter: good, GroupBy: pb.GroupBy_PREFIX, PrefixLen: 0}); err != nil {
		t.Fatalf("default prefix_len err = %v, want nil", err)
	}
}

func TestGetCallQualityMapsRows(t *testing.T) {
	reset(t)
	day := time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)
	ans := qualityCdr("ans", "a1", "27820001", "trunk-1", answerAnswered, day, 2*time.Second, 62*time.Second)
	unans := qualityCdr("unans", "a1", "27820002", "trunk-1", answerUnanswered, day.Add(time.Minute), 0, 20*time.Second)
	unk := qualityCdr("unk", "a2", "27820003", "trunk-2", answerUnknown, day.Add(2*time.Minute), 0, 30*time.Second)
	seed(t, ans, unans, unk)

	srv := &reportsServer{store: store}
	resp, err := srv.GetCallQuality(context.Background(), &pb.GetCallQualityRequest{
		Filter:  &pb.CdrFilter{From: "2026-11-12", To: "2026-11-13"},
		GroupBy: pb.GroupBy_ACCOUNT,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.GetRows()) != 2 {
		t.Fatalf("rows = %+v, want 2", resp.GetRows())
	}
	a1, a2 := resp.GetRows()[0], resp.GetRows()[1]
	if a1.GetKey() != "a1" || a1.GetAttempts() != 2 || a1.GetAnsweredCalls() != 1 ||
		a1.GetUnansweredCalls() != 1 || a1.GetUnknownCalls() != 0 || a1.GetKnownAttempts() != 2 {
		t.Fatalf("a1 = %+v", a1)
	}
	if a1.Asr == nil || *a1.Asr != 0.5 || a1.AcdSeconds == nil || *a1.AcdSeconds != 60 ||
		a1.PddAvgMs == nil || *a1.PddAvgMs != 2000 || a1.PddP95Ms == nil || *a1.PddP95Ms != 2000 {
		t.Fatalf("a1 metrics = %+v, want asr .5 acd 60 pdd avg 2000 p95 2000", a1)
	}
	if a2.GetKey() != "a2" || a2.GetAttempts() != 1 || a2.GetUnknownCalls() != 1 ||
		a2.GetKnownAttempts() != 0 || a2.Asr != nil || a2.AcdSeconds != nil ||
		a2.PddAvgMs != nil || a2.PddP95Ms != nil {
		t.Fatalf("a2 = %+v, want only an unknown call and nil metrics", a2)
	}

	tot := resp.GetTotals()
	if tot.GetAttempts() != 3 || tot.GetAnsweredCalls() != 1 || tot.GetUnansweredCalls() != 1 ||
		tot.GetUnknownCalls() != 1 || tot.GetKnownAttempts() != 2 {
		t.Fatalf("totals = %+v", tot)
	}
	if tot.Asr == nil || *tot.Asr != 0.5 || tot.AcdSeconds == nil || *tot.AcdSeconds != 60 ||
		tot.PddAvgMs == nil || *tot.PddAvgMs != 2000 || tot.PddP95Ms == nil || *tot.PddP95Ms != 2000 {
		t.Fatalf("totals metrics = %+v", tot)
	}
}

func TestGetCallQualityEmptySet(t *testing.T) {
	reset(t)
	srv := &reportsServer{store: store}
	resp, err := srv.GetCallQuality(context.Background(), &pb.GetCallQualityRequest{
		Filter:  &pb.CdrFilter{From: "2026-11-12", To: "2026-11-13"},
		GroupBy: pb.GroupBy_DAY,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.GetRows()) != 0 {
		t.Fatalf("rows = %+v, want none", resp.GetRows())
	}
	tot := resp.GetTotals()
	if tot == nil || tot.GetAttempts() != 0 || tot.Asr != nil || tot.AcdSeconds != nil ||
		tot.PddAvgMs != nil || tot.PddP95Ms != nil {
		t.Fatalf("totals = %+v, want zero counts and nil metrics", tot)
	}
}
