package main

import (
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "omnifoni/reports/gen/reportspb"
)

func qualityFacade(t *testing.T, cfg SLOConfig) *httptest.Server {
	t.Helper()
	return qualityFacadeWithAPI(t, cfg, &reportsServer{store: store})
}

func qualityFacadeWithAPI(t *testing.T, cfg SLOConfig, api API) *httptest.Server {
	t.Helper()
	h := &httpServer{api: api, auth: NewAuthenticator(fakeIdentity(t).URL), slo: cfg}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /reports/qos", h.CallQuality)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestHTTPQoSAuthAndScope(t *testing.T) {
	reset(t)
	day := time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)
	seed(t,
		qualityCdr("qa1", "a1", "27820001", "trunk-1", answerAnswered, day, time.Second, time.Minute),
		qualityCdr("qa2", "a2", "27820002", "trunk-1", answerAnswered, day.Add(time.Minute), time.Second, time.Minute),
	)
	srv := qualityFacade(t, SLOConfig{})
	q := "from=2026-11-12&to=2026-11-13&group_by=account"

	if code, _ := get(t, srv.URL+"/reports/qos?"+q, ""); code != http.StatusUnauthorized {
		t.Fatalf("no token = %d, want 401", code)
	}
	if code, _ := get(t, srv.URL+"/reports/qos?"+q, "user"); code != http.StatusOK {
		t.Fatalf("user role = %d, want 200 scoped to granted accounts", code)
	}

	code, body := get(t, srv.URL+"/reports/qos?"+q, "reseller")
	if code != http.StatusOK {
		t.Fatalf("reseller = %d, want 200 (%v)", code, body)
	}
	if rows := body["rows"].([]any); len(rows) != 1 || rows[0].(map[string]any)["key"] != "a1" {
		t.Fatalf("reseller rows = %v, want only a1", rows)
	}

	code, body = get(t, srv.URL+"/reports/qos?"+q+"&account_id=a2", "reseller")
	if code != http.StatusOK || len(body["rows"].([]any)) != 0 {
		t.Fatalf("cross-tenant filter = %d %v, want empty 200", code, body)
	}

	code, body = get(t, srv.URL+"/reports/qos?"+q+"&tenant_id=t2", "admin")
	if code != http.StatusOK {
		t.Fatalf("admin t2 = %d (%v)", code, body)
	}
	if rows := body["rows"].([]any); len(rows) != 1 || rows[0].(map[string]any)["key"] != "a2" {
		t.Fatalf("admin t2 rows = %v, want a2", rows)
	}

	if code, _ := get(t, srv.URL+"/reports/qos?"+q, "admin"); code != http.StatusBadRequest {
		t.Fatalf("admin without tenant = %d, want 400", code)
	}
	if code, _ := get(t, srv.URL+"/reports/qos?"+q+"&tenant_id=t9", "admin"); code != http.StatusBadGateway {
		t.Fatalf("identity failure = %d, want 502", code)
	}
	if code, _ := get(t, srv.URL+"/reports/qos?to=2026-11-13&group_by=account", "reseller"); code != http.StatusBadRequest {
		t.Fatalf("missing from = %d, want 400", code)
	}
	if code, _ := get(t, srv.URL+"/reports/qos?from=2026-11-12&to=2026-11-13", "reseller"); code != http.StatusBadRequest {
		t.Fatalf("missing group_by = %d, want 400", code)
	}
	if code, _ := get(t, srv.URL+"/reports/qos?from=2026-11-12&to=2026-11-13&group_by=bogus", "reseller"); code != http.StatusBadRequest {
		t.Fatalf("bad group_by = %d, want 400", code)
	}
	if code, _ := get(t, srv.URL+"/reports/qos?from=2026-11-12&to=2026-11-13&group_by=prefix&prefix_len=abc", "reseller"); code != http.StatusBadRequest {
		t.Fatalf("bad prefix_len = %d, want 400", code)
	}
}

func TestHTTPQoSJSONAndCSV(t *testing.T) {
	reset(t)
	day := time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)
	seed(t,
		qualityCdr("qj1", "a1", "27820001", "trunk-1", answerAnswered, day, time.Second, 61*time.Second),
		qualityCdr("qj2", "a1", "27820002", "trunk-1", answerUnanswered, day.Add(time.Minute), 0, 20*time.Second),
		qualityCdr("qj3", "a1", "27820003", "trunk-1", answerUnknown, day.Add(2*time.Minute), 0, 20*time.Second),
	)
	cfg := SLOConfig{ASRTarget: floatPtr(0.9), ACDMinSeconds: int64Ptr(5), PDDP95MaxMS: int64Ptr(100)}
	srv := qualityFacade(t, cfg)
	q := "from=2026-11-12&to=2026-11-13&group_by=destination"

	code, hdr, raw := getRaw(t, srv.URL+"/reports/qos?"+q, "reseller")
	if code != http.StatusOK {
		t.Fatalf("json = %d (%s)", code, raw)
	}
	if !strings.HasPrefix(hdr.Get("Content-Type"), "application/json") {
		t.Fatalf("content-type = %q", hdr.Get("Content-Type"))
	}
	if strings.Contains(raw, "NaN") {
		t.Fatalf("json contains NaN: %s", raw)
	}
	code, body := get(t, srv.URL+"/reports/qos?"+q, "reseller")
	if code != http.StatusOK {
		t.Fatalf("json = %d (%v)", code, body)
	}
	rows := body["rows"].([]any)
	if len(rows) != 3 {
		t.Fatalf("rows = %v, want 3", rows)
	}
	byKey := map[string]map[string]any{}
	for _, rawRow := range rows {
		row := rawRow.(map[string]any)
		byKey[row["key"].(string)] = row
	}
	answered := byKey["27820001"]
	if answered["asr"].(float64) != 1 || answered["acd_seconds"].(float64) != 60 ||
		answered["pdd_avg_ms"].(float64) != 1000 || answered["pdd_p95_ms"].(float64) != 1000 {
		t.Fatalf("answered = %v", answered)
	}
	unanswered := byKey["27820002"]
	if unanswered["asr"].(float64) != 0 || unanswered["acd_seconds"] != nil ||
		unanswered["pdd_avg_ms"] != nil || unanswered["pdd_p95_ms"] != nil {
		t.Fatalf("unanswered = %v, want asr 0 and null timings", unanswered)
	}
	unknown := byKey["27820003"]
	if unknown["asr"] != nil || unknown["acd_seconds"] != nil ||
		unknown["pdd_avg_ms"] != nil || unknown["pdd_p95_ms"] != nil {
		t.Fatalf("unknown = %v, want every metric null", unknown)
	}
	asrSLO := unanswered["slo"].(map[string]any)
	if asrSLO["status"] != SLOStatusBreached ||
		len(asrSLO["breaches"].([]any)) != 1 || asrSLO["breaches"].([]any)[0] != "asr" {
		t.Fatalf("unanswered slo = %v", asrSLO)
	}
	if got := asrSLO["insufficient"].([]any); len(got) != 2 || got[0] != "acd" || got[1] != "pdd_p95" {
		t.Fatalf("unanswered insufficient = %v", got)
	}
	if targets := asrSLO["targets"].(map[string]any); targets["asr"].(float64) != 0.9 ||
		targets["acd_min_seconds"].(float64) != 5 || targets["pdd_p95_max_ms"].(float64) != 100 {
		t.Fatalf("targets = %v", targets)
	}
	if unknown["slo"].(map[string]any)["status"] != SLOStatusInsufficientData {
		t.Fatalf("unknown slo = %v", unknown["slo"])
	}
	totals := body["totals"].(map[string]any)
	if totals["key"] != "" || totals["attempts"].(float64) != 3 || totals["answered_calls"].(float64) != 1 ||
		totals["unanswered_calls"].(float64) != 1 || totals["unknown_calls"].(float64) != 1 ||
		totals["known_attempts"].(float64) != 2 || totals["asr"].(float64) != 0.5 {
		t.Fatalf("totals = %v", totals)
	}
	if totals["slo"].(map[string]any)["status"] != SLOStatusBreached {
		t.Fatalf("totals slo = %v", totals["slo"])
	}

	code, hdr, raw = getRaw(t, srv.URL+"/reports/qos?"+q+"&format=csv", "reseller")
	if code != http.StatusOK {
		t.Fatalf("csv = %d (%s)", code, raw)
	}
	if ct := hdr.Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Fatalf("content-type = %q", ct)
	}
	if cd := hdr.Get("Content-Disposition"); !strings.Contains(cd, `filename="reports-qos-`) {
		t.Fatalf("content-disposition = %q", cd)
	}
	recs, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 5 { // header + 3 rows + TOTAL
		t.Fatalf("csv records = %d (%q), want 5", len(recs), raw)
	}
	wantHeader := "key,attempts,answered_calls,unanswered_calls,unknown_calls,known_attempts,asr,acd_seconds," +
		"pdd_avg_ms,pdd_p95_ms,status,breaches,insufficient,target_asr,target_acd_min_seconds,target_pdd_p95_max_ms"
	if got := strings.Join(recs[0], ","); got != wantHeader {
		t.Fatalf("csv header = %q", got)
	}
	// Column order: key 0, asr 6, acd 7, pdd avg 8, pdd p95 9, status 10, breaches 11, insufficient 12.
	if recs[2][0] != "27820002" || recs[2][6] != "0" || recs[2][7] != "" || recs[2][8] != "" || recs[2][9] != "" {
		t.Fatalf("unanswered csv row = %v, want asr 0 and empty timings", recs[2])
	}
	if recs[2][10] != SLOStatusBreached || recs[2][11] != "asr" || recs[2][12] != "acd|pdd_p95" {
		t.Fatalf("unanswered csv slo = %v", recs[2])
	}
	if recs[3][0] != "27820003" || recs[3][6] != "" || recs[3][10] != SLOStatusInsufficientData ||
		recs[3][12] != "asr|acd|pdd_p95" {
		t.Fatalf("unknown csv row = %v", recs[3])
	}
	total := recs[4]
	if total[0] != "TOTAL" || total[1] != "3" || total[6] != "0.5" || total[10] != SLOStatusBreached ||
		total[11] != "asr|pdd_p95" || total[12] != "" || total[13] != "0.9" ||
		total[14] != "5" || total[15] != "100" {
		t.Fatalf("TOTAL csv row = %v", total)
	}

	if code, _, _ := getRaw(t, srv.URL+"/reports/qos?"+q+"&format=bogus", "reseller"); code != http.StatusBadRequest {
		t.Fatalf("bogus format = %d, want 400", code)
	}
}

func TestHTTPQoSEmptyScope(t *testing.T) {
	reset(t)
	day := time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)
	seed(t, qualityCdr("qe1", "a1", "27820001", "trunk-1", answerAnswered, day, time.Second, time.Minute))
	srv := qualityFacade(t, SLOConfig{ASRTarget: floatPtr(0.9)})
	q := "from=2026-11-12&to=2026-11-13&group_by=account"

	code, body := get(t, srv.URL+"/reports/qos?"+q, "empty")
	if code != http.StatusOK {
		t.Fatalf("empty json = %d (%v)", code, body)
	}
	if rows := body["rows"].([]any); len(rows) != 0 {
		t.Fatalf("empty rows = %v, want none", rows)
	}
	totals := body["totals"].(map[string]any)
	if totals["attempts"].(float64) != 0 || totals["asr"] != nil ||
		totals["slo"].(map[string]any)["status"] != SLOStatusInsufficientData {
		t.Fatalf("empty totals = %v", totals)
	}

	code, _, raw := getRaw(t, srv.URL+"/reports/qos?"+q+"&format=csv", "empty")
	if code != http.StatusOK {
		t.Fatalf("empty csv = %d (%s)", code, raw)
	}
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "key,attempts,") {
		t.Fatalf("empty csv = %q, want header only", raw)
	}
}

type qualityErrorAPI struct {
	API
	err error
}

func (q qualityErrorAPI) GetCallQuality(context.Context, *pb.GetCallQualityRequest) (*pb.GetCallQualityResponse, error) {
	return nil, q.err
}

func TestHTTPQoSSourceErrors(t *testing.T) {
	q := "from=2026-11-12&to=2026-11-13&group_by=account"
	down := qualityFacadeWithAPI(t, SLOConfig{},
		qualityErrorAPI{err: status.Error(codes.Unavailable, "down")})
	if code, _ := get(t, down.URL+"/reports/qos?"+q, "reseller"); code != http.StatusServiceUnavailable {
		t.Fatalf("outage = %d, want 503", code)
	}
	bad := qualityFacadeWithAPI(t, SLOConfig{},
		qualityErrorAPI{err: status.Error(codes.InvalidArgument, "bad")})
	if code, _ := get(t, bad.URL+"/reports/qos?"+q, "reseller"); code != http.StatusBadRequest {
		t.Fatalf("invalid argument = %d, want 400", code)
	}
}

// qosCapAPI answers every quality query with one row more than the CSV cap.
type qosCapAPI struct {
	API
}

func (qosCapAPI) GetCallQuality(context.Context, *pb.GetCallQualityRequest) (*pb.GetCallQualityResponse, error) {
	rows := make([]*pb.CallQualityRow, 0, csvMaxRows+1)
	for i := 0; i < csvMaxRows+1; i++ {
		rows = append(rows, &pb.CallQualityRow{Key: fmt.Sprintf("k%05d", i), Attempts: 1})
	}
	return &pb.GetCallQualityResponse{Rows: rows, Totals: &pb.CallQualityRow{Key: "TOTAL"}}, nil
}

// TestHTTPQoSCSVCap: a QoS CSV write stops at csvMaxRows data rows and still
// appends the totals row, like every other CSV report.
func TestHTTPQoSCSVCap(t *testing.T) {
	srv := qualityFacadeWithAPI(t, SLOConfig{}, qosCapAPI{})
	code, _, body := getRaw(t, srv.URL+"/reports/qos?from=2026-11-12&to=2026-11-13&group_by=account&format=csv", "reseller")
	if code != http.StatusOK {
		t.Fatalf("code = %d", code)
	}
	lines := strings.Split(strings.TrimSpace(body), "\n")
	if len(lines) != csvMaxRows+2 {
		t.Fatalf("lines = %d, want %d (header + %d rows + total)", len(lines), csvMaxRows+2, csvMaxRows)
	}
}
