package main

import (
	"context"
	"encoding/csv"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func sloReset(t *testing.T) {
	t.Helper()
	if _, err := schedDB.pool.Exec(context.Background(),
		`TRUNCATE qos_slo_targets`); err != nil {
		t.Fatal(err)
	}
}

// sloFacade serves the QoS report plus the target routes with an optional
// target store, mirroring main.go's wiring.
func sloFacade(t *testing.T, cfg SLOConfig, schedStore *SchedStore) *httptest.Server {
	t.Helper()
	h := &httpServer{
		api: &reportsServer{store: store}, auth: NewAuthenticator(fakeIdentity(t).URL),
		slo: cfg, sloStore: schedStore,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /reports/qos", h.CallQuality)
	mux.HandleFunc("GET /qos-slo-targets", h.GetQoSSLOTargets)
	mux.HandleFunc("PUT /qos-slo-targets", h.PutQoSSLOTargets)
	mux.HandleFunc("DELETE /qos-slo-targets", h.DeleteQoSSLOTargets)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestQoSSLOTargetStore(t *testing.T) {
	if schedDB == nil {
		t.Fatal("sched store not initialized (see store_test.go TestMain)")
	}
	sloReset(t)
	ctx := context.Background()

	if _, err := schedDB.GetQoSSLOTarget(ctx, "t1"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("missing row err = %v, want ErrNoRows", err)
	}

	got, err := schedDB.UpsertQoSSLOTarget(ctx, QoSSLOTarget{
		TenantID: "t1", ASR: floatPtr(0.8), ACDMinSeconds: int64Ptr(20),
		PDDP95MaxMS: int64Ptr(1500), UpdatedBy: "u1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.TenantID != "t1" || got.ASR == nil || *got.ASR != 0.8 ||
		got.ACDMinSeconds == nil || *got.ACDMinSeconds != 20 ||
		got.PDDP95MaxMS == nil || *got.PDDP95MaxMS != 1500 || got.UpdatedBy != "u1" {
		t.Fatalf("upsert = %+v", got)
	}
	if got.UpdatedAt.IsZero() {
		t.Fatal("updated_at not set")
	}

	// PUT is a full replacement: fields the body omits are cleared.
	got, err = schedDB.UpsertQoSSLOTarget(ctx, QoSSLOTarget{
		TenantID: "t1", ACDMinSeconds: int64Ptr(30), UpdatedBy: "u2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.ASR != nil || got.PDDP95MaxMS != nil ||
		got.ACDMinSeconds == nil || *got.ACDMinSeconds != 30 || got.UpdatedBy != "u2" {
		t.Fatalf("replacement = %+v", got)
	}

	// The DB CHECKs mirror the HTTP validation, so a direct write cannot
	// smuggle in a target the evaluator would misread.
	if _, err := schedDB.pool.Exec(ctx,
		`UPDATE qos_slo_targets SET asr = 1.5 WHERE tenant_id = 't1'`); err == nil {
		t.Fatal("asr > 1 accepted by the CHECK")
	}
	if _, err := schedDB.pool.Exec(ctx,
		`UPDATE qos_slo_targets SET acd_min_seconds = 0 WHERE tenant_id = 't1'`); err == nil {
		t.Fatal("acd_min_seconds = 0 accepted by the CHECK")
	}

	if err := schedDB.DeleteQoSSLOTarget(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := schedDB.GetQoSSLOTarget(ctx, "t1"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("after delete err = %v, want ErrNoRows", err)
	}
	if err := schedDB.DeleteQoSSLOTarget(ctx, "t1"); err != nil {
		t.Fatalf("deleting a missing row: %v", err)
	}
}

func TestSLOConfigWithOverrides(t *testing.T) {
	def := SLOConfig{
		ASRTarget: floatPtr(0.9), ACDMinSeconds: int64Ptr(5), PDDP95MaxMS: int64Ptr(100),
	}
	if got := def.withOverrides(nil); !sloConfigEqual(got, def) {
		t.Fatalf("nil overrides = %+v, want defaults", got)
	}
	if got := def.withOverrides(&QoSSLOTarget{}); !sloConfigEqual(got, def) {
		t.Fatalf("empty overrides = %+v, want defaults", got)
	}
	got := def.withOverrides(&QoSSLOTarget{ASR: floatPtr(0.4), PDDP95MaxMS: int64Ptr(250)})
	if got.ASRTarget == nil || *got.ASRTarget != 0.4 {
		t.Fatalf("asr override = %+v", got.ASRTarget)
	}
	if got.ACDMinSeconds == nil || *got.ACDMinSeconds != 5 {
		t.Fatalf("acd should inherit default, got %+v", got.ACDMinSeconds)
	}
	if got.PDDP95MaxMS == nil || *got.PDDP95MaxMS != 250 {
		t.Fatalf("pdd override = %+v", got.PDDP95MaxMS)
	}
}

func sloConfigEqual(a, b SLOConfig) bool {
	eqF := func(x, y *float64) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	eqI := func(x, y *int64) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	return eqF(a.ASRTarget, b.ASRTarget) && eqI(a.ACDMinSeconds, b.ACDMinSeconds) &&
		eqI(a.PDDP95MaxMS, b.PDDP95MaxMS)
}

func TestQoSSLOTargetsHTTP(t *testing.T) {
	sloReset(t)
	def := SLOConfig{
		ASRTarget: floatPtr(0.9), ACDMinSeconds: int64Ptr(5), PDDP95MaxMS: int64Ptr(100),
	}
	srv := sloFacade(t, def, schedDB)
	base := srv.URL + "/qos-slo-targets"

	if code, _ := doJSON(t, http.MethodGet, base, "", ""); code != http.StatusUnauthorized {
		t.Fatalf("no token = %d, want 401", code)
	}
	if code, _ := doJSON(t, http.MethodGet, base, "admin", ""); code != http.StatusBadRequest {
		t.Fatalf("admin without tenant = %d, want 400", code)
	}

	code, body := doJSON(t, http.MethodGet, base+"?tenant_id=t1", "admin", "")
	if code != http.StatusOK {
		t.Fatalf("admin get = %d %v", code, body)
	}
	if body["tenant_id"] != "t1" || body["overrides"] != nil || body["updated_by"] != nil {
		t.Fatalf("fresh view = %v", body)
	}
	if eff := body["effective"].(map[string]any); eff["asr"].(float64) != 0.9 ||
		eff["acd_min_seconds"].(float64) != 5 || eff["pdd_p95_max_ms"].(float64) != 100 {
		t.Fatalf("fresh effective = %v", eff)
	}

	if code, _ := doJSON(t, http.MethodPut, base+"?tenant_id=t1", "reseller", `{"asr":0.5}`); code != http.StatusForbidden {
		t.Fatalf("reseller put = %d, want 403", code)
	}
	if code, _ := doJSON(t, http.MethodPut, base, "user", `{"asr":0.5}`); code != http.StatusForbidden {
		t.Fatalf("user put = %d, want 403", code)
	}
	if code, _ := doJSON(t, http.MethodDelete, base+"?tenant_id=t1", "reseller", ""); code != http.StatusForbidden {
		t.Fatalf("reseller delete = %d, want 403", code)
	}

	for _, bad := range []string{
		`{"asr":0}`, `{"asr":1.5}`, `{"asr":-0.1}`,
		`{"acd_min_seconds":0}`, `{"pdd_p95_max_ms":0}`, `not json`,
	} {
		if code, _ := doJSON(t, http.MethodPut, base+"?tenant_id=t1", "admin", bad); code != http.StatusBadRequest {
			t.Fatalf("put %q = %d, want 400", bad, code)
		}
	}

	code, body = doJSON(t, http.MethodPut, base+"?tenant_id=t1", "admin", `{"asr":0.5}`)
	if code != http.StatusOK {
		t.Fatalf("put = %d %v", code, body)
	}
	ov := body["overrides"].(map[string]any)
	if ov["asr"].(float64) != 0.5 || ov["acd_min_seconds"] != nil || ov["pdd_p95_max_ms"] != nil {
		t.Fatalf("overrides = %v", ov)
	}
	if eff := body["effective"].(map[string]any); eff["asr"].(float64) != 0.5 ||
		eff["acd_min_seconds"].(float64) != 5 || eff["pdd_p95_max_ms"].(float64) != 100 {
		t.Fatalf("effective merge = %v", eff)
	}
	if body["updated_by"] != "u1" || body["updated_at"] == nil {
		t.Fatalf("audit fields = %v", body)
	}

	// Resellers and plain users read their own tenant without tenant_id.
	for _, token := range []string{"reseller", "user"} {
		code, body = doJSON(t, http.MethodGet, base, token, "")
		if code != http.StatusOK {
			t.Fatalf("%s get = %d %v", token, code, body)
		}
		if body["tenant_id"] != "t1" || body["overrides"].(map[string]any)["asr"].(float64) != 0.5 {
			t.Fatalf("%s view = %v", token, body)
		}
	}
	// Overrides are per tenant.
	if code, body = doJSON(t, http.MethodGet, base+"?tenant_id=t2", "admin", ""); code != http.StatusOK ||
		body["overrides"] != nil {
		t.Fatalf("t2 view = %d %v", code, body)
	}

	// An all-null body removes the row.
	code, body = doJSON(t, http.MethodPut, base+"?tenant_id=t1", "admin", `{}`)
	if code != http.StatusOK || body["overrides"] != nil {
		t.Fatalf("clear put = %d %v", code, body)
	}
	code, _ = doJSON(t, http.MethodPut, base+"?tenant_id=t1", "admin", `{"acd_min_seconds":45}`)
	if code != http.StatusOK {
		t.Fatalf("put acd = %d", code)
	}
	if code, _ := doJSON(t, http.MethodDelete, base+"?tenant_id=t1", "admin", ""); code != http.StatusNoContent {
		t.Fatalf("delete = %d, want 204", code)
	}
	if code, body = doJSON(t, http.MethodGet, base+"?tenant_id=t1", "admin", ""); code != http.StatusOK ||
		body["overrides"] != nil {
		t.Fatalf("after delete = %d %v", code, body)
	}
	if code, _ := doJSON(t, http.MethodDelete, base+"?tenant_id=t1", "admin", ""); code != http.StatusNoContent {
		t.Fatalf("second delete = %d, want 204", code)
	}
}

func TestQoSSLOUnavailableWithoutStore(t *testing.T) {
	srv := sloFacade(t, SLOConfig{}, nil)
	base := srv.URL + "/qos-slo-targets"
	for _, tc := range []struct{ method, token, body string }{
		{http.MethodGet, "admin", ""},
		{http.MethodPut, "admin", `{"asr":0.5}`},
		{http.MethodDelete, "admin", ""},
	} {
		code, body := doJSON(t, tc.method, base+"?tenant_id=t1", tc.token, tc.body)
		if code != http.StatusServiceUnavailable || body["error"] != "slo_unavailable" {
			t.Fatalf("%s = %d %v, want 503 slo_unavailable", tc.method, code, body)
		}
	}
}

func TestHTTPQoSUsesTenantOverride(t *testing.T) {
	reset(t)
	sloReset(t)
	ctx := context.Background()
	day := time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)
	seed(t,
		qualityCdr("qo1", "a1", "27820001", "trunk-1", answerAnswered, day, time.Second, time.Minute),
		qualityCdr("qo2", "a1", "27820002", "trunk-1", answerUnanswered, day.Add(time.Minute), 0, time.Minute),
	)
	if _, err := schedDB.UpsertQoSSLOTarget(ctx, QoSSLOTarget{
		TenantID: "t1", ASR: floatPtr(0.4), UpdatedBy: "u1",
	}); err != nil {
		t.Fatal(err)
	}
	srv := sloFacade(t, SLOConfig{ASRTarget: floatPtr(0.9)}, schedDB)
	q := "from=2026-11-12&to=2026-11-13&group_by=account"

	code, body := get(t, srv.URL+"/reports/qos?"+q, "reseller")
	if code != http.StatusOK {
		t.Fatalf("json = %d %v", code, body)
	}
	row := body["rows"].([]any)[0].(map[string]any)
	slo := row["slo"].(map[string]any)
	if slo["status"] != SLOStatusMet {
		t.Fatalf("tenant override status = %v, want met", slo["status"])
	}
	if targets := slo["targets"].(map[string]any); targets["asr"].(float64) != 0.4 ||
		targets["acd_min_seconds"] != nil || targets["pdd_p95_max_ms"] != nil {
		t.Fatalf("tenant targets = %v", targets)
	}
	// The totals use the same merged config, not just the per-row evaluation.
	if totals := body["totals"].(map[string]any)["slo"].(map[string]any); totals["status"] != SLOStatusMet {
		t.Fatalf("totals slo = %v", totals)
	}

	// A tenant without overrides keeps the process default and breaches.
	if code, body = get(t, srv.URL+"/reports/qos?"+q+"&tenant_id=t2", "admin"); code != http.StatusOK {
		t.Fatalf("admin t2 = %d %v", code, body)
	}

	code, _, raw := getRaw(t, srv.URL+"/reports/qos?"+q+"&format=csv", "reseller")
	if code != http.StatusOK {
		t.Fatalf("csv = %d (%s)", code, raw)
	}
	recs, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	// header, account row, TOTAL. status 10, targets 13-15.
	if recs[1][10] != SLOStatusMet || recs[1][13] != "0.4" || recs[1][14] != "" || recs[1][15] != "" {
		t.Fatalf("csv row = %v", recs[1])
	}
	if recs[2][0] != "TOTAL" || recs[2][10] != SLOStatusMet || recs[2][13] != "0.4" {
		t.Fatalf("csv total = %v", recs[2])
	}
}

func TestRunScheduleNowUsesTenantSLOOverride(t *testing.T) {
	schedReset(t)
	reset(t)
	sloReset(t)
	ctx := context.Background()
	sch, err := schedDB.CreateSchedule(ctx, Schedule{
		TenantID: "t1", AccountIDs: []string{"a1"}, ReportKind: "qos",
		WindowKind: "last_day", GroupBy: "account", PrefixLen: 3,
		Frequency: "daily", AtHour: 0, AtMinute: 0, Enabled: true, CreatedBy: "tester",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	seed(t,
		qualityCdr("qt1", "a1", "27820001", "trunk-1", answerAnswered, now.Add(-3*time.Minute), time.Second, time.Minute),
		qualityCdr("qt2", "a1", "27820002", "trunk-1", answerUnanswered, now.Add(-2*time.Minute), 0, time.Minute),
	)
	if _, err := schedDB.UpsertQoSSLOTarget(ctx, QoSSLOTarget{
		TenantID: "t1", ASR: floatPtr(0.4), UpdatedBy: "u1",
	}); err != nil {
		t.Fatal(err)
	}
	// The process default would breach (ASR 0.5 < 0.9); the tenant override
	// (0.4) must win for a scheduled render.
	s := NewScheduler(schedDB, &reportsServer{store: store}, &fakePublisher{}, nil,
		SLOConfig{ASRTarget: floatPtr(0.9)})
	a, err := s.RunScheduleNow(ctx, sch)
	if err != nil {
		t.Fatal(err)
	}
	_, body, err := schedDB.GetArtifact(ctx, sch.ScheduleID, a.ArtifactID)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(body), "\n")
	if len(lines) != 3 { // header + account row + TOTAL
		t.Fatalf("lines = %q", lines)
	}
	if !strings.Contains(lines[1], ",met,,,0.4,,") {
		t.Fatalf("row slo = %q, want met with target_asr 0.4", lines[1])
	}
	if !strings.HasPrefix(lines[2], "TOTAL,") || !strings.Contains(lines[2], ",met,,,0.4,,") {
		t.Fatalf("total slo = %q", lines[2])
	}
}
