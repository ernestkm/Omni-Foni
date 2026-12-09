package main

import (
	"context"
	"encoding/csv"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	pb "omnifoni/reports/gen/reportspb"
)

func TestRenderReportCSVQoS(t *testing.T) {
	api := &renderAPI{quality: &pb.GetCallQualityResponse{
		Rows: []*pb.CallQualityRow{
			{Key: "a1", Attempts: 2, AnsweredCalls: 1, UnansweredCalls: 1, KnownAttempts: 2,
				Asr: floatPtr(0.5), AcdSeconds: floatPtr(10), PddAvgMs: floatPtr(20), PddP95Ms: int64Ptr(50)},
			{Key: "a2", Attempts: 1, UnknownCalls: 1},
		},
		Totals: &pb.CallQualityRow{
			Attempts: 3, AnsweredCalls: 1, UnansweredCalls: 1, KnownAttempts: 2,
			Asr: floatPtr(0.5), AcdSeconds: floatPtr(10), PddAvgMs: floatPtr(20), PddP95Ms: int64Ptr(50),
		},
	}}
	cfg := SLOConfig{ASRTarget: floatPtr(0.9), ACDMinSeconds: int64Ptr(5), PDDP95MaxMS: int64Ptr(100)}
	body, rows, err := renderReportCSV(context.Background(), api,
		Schedule{ReportKind: "qos", GroupBy: "account", AccountIDs: []string{"a1"}},
		time.Time{}, time.Time{}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Fatalf("rows = %d, want 2", rows)
	}
	if api.qualityReq.GetGroupBy() != pb.GroupBy_ACCOUNT {
		t.Fatalf("group_by = %v, want ACCOUNT", api.qualityReq.GetGroupBy())
	}
	recs, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 4 { // header + 2 rows + TOTAL
		t.Fatalf("records = %d (%q)", len(recs), body)
	}
	if got := strings.Join(recs[0], ","); got != strings.Join(qualityCSVHeader, ",") {
		t.Fatalf("header = %q", got)
	}
	// key 0, asr 6, acd 7, pdd avg 8, pdd p95 9, status 10, breaches 11,
	// insufficient 12, targets 13-15.
	r := recs[1]
	if r[0] != "a1" || r[6] != "0.5" || r[7] != "10" || r[8] != "20" || r[9] != "50" ||
		r[10] != SLOStatusBreached || r[11] != "asr" || r[12] != "" ||
		r[13] != "0.9" || r[14] != "5" || r[15] != "100" {
		t.Fatalf("a1 row = %v", r)
	}
	if r := recs[2]; r[0] != "a2" || r[6] != "" || r[7] != "" || r[8] != "" || r[9] != "" ||
		r[10] != SLOStatusInsufficientData || r[11] != "" || r[12] != "asr|acd|pdd_p95" {
		t.Fatalf("a2 row = %v, want empty nulls and insufficient tokens", r)
	}
	if r := recs[3]; r[0] != "TOTAL" || r[1] != "3" || r[6] != "0.5" ||
		r[10] != SLOStatusBreached || r[11] != "asr" {
		t.Fatalf("TOTAL row = %v", r)
	}
}

func TestRenderReportCSVQoSPrefixGroup(t *testing.T) {
	api := &renderAPI{quality: &pb.GetCallQualityResponse{Rows: []*pb.CallQualityRow{
		{Key: "278", Attempts: 1, AnsweredCalls: 1, KnownAttempts: 1, Asr: floatPtr(1)},
	}}}
	_, _, err := renderReportCSV(context.Background(), api,
		Schedule{ReportKind: "qos", GroupBy: "prefix", PrefixLen: 5, AccountIDs: []string{"a1"}},
		time.Time{}, time.Time{}, SLOConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if api.qualityReq.GetGroupBy() != pb.GroupBy_PREFIX || api.qualityReq.GetPrefixLen() != 5 {
		t.Fatalf("prefix request = %v", api.qualityReq)
	}
}

func TestRenderReportCSVQoSCapKeepsTotal(t *testing.T) {
	const groups = csvMaxRows + 1
	rows := make([]*pb.CallQualityRow, 0, groups)
	for i := 0; i < groups; i++ {
		rows = append(rows, &pb.CallQualityRow{Key: fmt.Sprintf("k%05d", i), Attempts: 1})
	}
	api := &renderAPI{quality: &pb.GetCallQualityResponse{
		Rows:   rows,
		Totals: &pb.CallQualityRow{Attempts: groups},
	}}
	body, n, err := renderReportCSV(context.Background(), api,
		Schedule{ReportKind: "qos", GroupBy: "destination", AccountIDs: []string{"a1"}},
		time.Time{}, time.Time{}, SLOConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if n != csvMaxRows {
		t.Fatalf("rows = %d, want %d", n, csvMaxRows)
	}
	lines := strings.Split(strings.TrimSpace(body), "\n")
	if len(lines) != csvMaxRows+2 {
		t.Fatalf("lines = %d, want %d", len(lines), csvMaxRows+2)
	}
	if last := lines[len(lines)-1]; !strings.HasPrefix(last, "TOTAL,"+strconv.Itoa(groups)+",") {
		t.Fatalf("total row = %q", last)
	}
}
