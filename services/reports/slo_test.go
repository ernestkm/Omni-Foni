package main

import (
	"reflect"
	"testing"
)

func floatPtr(v float64) *float64 { return &v }
func int64Ptr(v int64) *int64     { return &v }

func getenvFrom(env map[string]string) func(string) string {
	return func(key string) string { return env[key] }
}

func TestParseSLOConfig(t *testing.T) {
	cases := []struct {
		name    string
		env     map[string]string
		want    SLOConfig
		wantErr bool
	}{
		{name: "unset", env: nil, want: SLOConfig{}},
		{name: "explicit empty is unconfigured", env: map[string]string{
			"REPORTS_QOS_ASR_TARGET":      "",
			"REPORTS_QOS_ACD_MIN_SECONDS": "",
			"REPORTS_QOS_PDD_P95_MAX_MS":  "",
		}, want: SLOConfig{}},
		{name: "partial asr", env: map[string]string{
			"REPORTS_QOS_ASR_TARGET": "0.9",
		}, want: SLOConfig{ASRTarget: floatPtr(0.9)}},
		{name: "partial acd", env: map[string]string{
			"REPORTS_QOS_ACD_MIN_SECONDS": "30",
		}, want: SLOConfig{ACDMinSeconds: int64Ptr(30)}},
		{name: "partial pdd", env: map[string]string{
			"REPORTS_QOS_PDD_P95_MAX_MS": "2000",
		}, want: SLOConfig{PDDP95MaxMS: int64Ptr(2000)}},
		{name: "all set", env: map[string]string{
			"REPORTS_QOS_ASR_TARGET":      "1",
			"REPORTS_QOS_ACD_MIN_SECONDS": "1",
			"REPORTS_QOS_PDD_P95_MAX_MS":  "1",
		}, want: SLOConfig{
			ASRTarget: floatPtr(1), ACDMinSeconds: int64Ptr(1), PDDP95MaxMS: int64Ptr(1)}},
		{name: "asr zero invalid", env: map[string]string{"REPORTS_QOS_ASR_TARGET": "0"}, wantErr: true},
		{name: "asr negative invalid", env: map[string]string{"REPORTS_QOS_ASR_TARGET": "-0.1"}, wantErr: true},
		{name: "asr above one invalid", env: map[string]string{"REPORTS_QOS_ASR_TARGET": "1.1"}, wantErr: true},
		{name: "asr nan invalid", env: map[string]string{"REPORTS_QOS_ASR_TARGET": "NaN"}, wantErr: true},
		{name: "asr inf invalid", env: map[string]string{"REPORTS_QOS_ASR_TARGET": "Inf"}, wantErr: true},
		{name: "asr junk invalid", env: map[string]string{"REPORTS_QOS_ASR_TARGET": "abc"}, wantErr: true},
		{name: "acd zero invalid", env: map[string]string{"REPORTS_QOS_ACD_MIN_SECONDS": "0"}, wantErr: true},
		{name: "acd negative invalid", env: map[string]string{"REPORTS_QOS_ACD_MIN_SECONDS": "-5"}, wantErr: true},
		{name: "acd float invalid", env: map[string]string{"REPORTS_QOS_ACD_MIN_SECONDS": "1.5"}, wantErr: true},
		{name: "acd junk invalid", env: map[string]string{"REPORTS_QOS_ACD_MIN_SECONDS": "abc"}, wantErr: true},
		{name: "pdd zero invalid", env: map[string]string{"REPORTS_QOS_PDD_P95_MAX_MS": "0"}, wantErr: true},
		{name: "pdd negative invalid", env: map[string]string{"REPORTS_QOS_PDD_P95_MAX_MS": "-1"}, wantErr: true},
		{name: "pdd float invalid", env: map[string]string{"REPORTS_QOS_PDD_P95_MAX_MS": "1.5"}, wantErr: true},
		{name: "pdd junk invalid", env: map[string]string{"REPORTS_QOS_PDD_P95_MAX_MS": "abc"}, wantErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseSLOConfig(getenvFrom(c.env))
			if c.wantErr {
				if err == nil {
					t.Fatalf("err = nil, want error (got %+v)", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("config = %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestEvaluateSLOTargetsAreReported(t *testing.T) {
	cfg := SLOConfig{ASRTarget: floatPtr(0.9), ACDMinSeconds: int64Ptr(30), PDDP95MaxMS: int64Ptr(2000)}
	eval := evaluateSLO(cfg, QualityRow{})
	if eval.Targets.ASR == nil || *eval.Targets.ASR != 0.9 ||
		eval.Targets.ACDMinSeconds == nil || *eval.Targets.ACDMinSeconds != 30 ||
		eval.Targets.PDDP95MaxMS == nil || *eval.Targets.PDDP95MaxMS != 2000 {
		t.Fatalf("targets = %+v, want all configured", eval.Targets)
	}
	none := evaluateSLO(SLOConfig{}, QualityRow{})
	if none.Targets.ASR != nil || none.Targets.ACDMinSeconds != nil || none.Targets.PDDP95MaxMS != nil {
		t.Fatalf("targets = %+v, want all nil", none.Targets)
	}
}

func TestEvaluateSLOTokensAreStable(t *testing.T) {
	// Breaches and insufficient tokens follow the asr, acd, pdd_p95 order.
	cfg := SLOConfig{ASRTarget: floatPtr(0.9), ACDMinSeconds: int64Ptr(30), PDDP95MaxMS: int64Ptr(100)}
	eval := evaluateSLO(cfg, QualityRow{
		ASR: floatPtr(0.5), ACDSeconds: floatPtr(20), PDDP95MS: int64Ptr(1500)})
	if want := []string{"asr", "acd", "pdd_p95"}; !reflect.DeepEqual(eval.Breaches, want) {
		t.Fatalf("breaches = %v, want %v", eval.Breaches, want)
	}
	if len(eval.Insufficient) != 0 {
		t.Fatalf("insufficient = %v, want none", eval.Insufficient)
	}
	eval = evaluateSLO(cfg, QualityRow{})
	if want := []string{"asr", "acd", "pdd_p95"}; !reflect.DeepEqual(eval.Insufficient, want) {
		t.Fatalf("insufficient = %v, want %v", eval.Insufficient, want)
	}
	if len(eval.Breaches) != 0 {
		t.Fatalf("breaches = %v, want none", eval.Breaches)
	}
}

func TestEvaluateSLO(t *testing.T) {
	row := QualityRow{
		ASR: floatPtr(0.5), ACDSeconds: floatPtr(20), PDDAvgMS: floatPtr(1000), PDDP95MS: int64Ptr(1500),
	}
	without := func(drop func(*QualityRow)) QualityRow {
		r := row
		drop(&r)
		return r
	}
	cases := []struct {
		name         string
		cfg          SLOConfig
		row          QualityRow
		status       string
		breaches     []string
		insufficient []string
	}{
		{name: "no targets is not_configured", cfg: SLOConfig{}, row: row,
			status: SLOStatusNotConfigured, breaches: []string{}, insufficient: []string{}},
		{name: "all configured and passing is met",
			cfg: SLOConfig{ASRTarget: floatPtr(0.5), ACDMinSeconds: int64Ptr(20), PDDP95MaxMS: int64Ptr(1500)},
			row: row, status: SLOStatusMet, breaches: []string{}, insufficient: []string{}},
		{name: "asr exact boundary passes", cfg: SLOConfig{ASRTarget: floatPtr(0.5)}, row: row,
			status: SLOStatusMet, breaches: []string{}, insufficient: []string{}},
		{name: "acd exact boundary passes", cfg: SLOConfig{ACDMinSeconds: int64Ptr(20)}, row: row,
			status: SLOStatusMet, breaches: []string{}, insufficient: []string{}},
		{name: "pdd exact boundary passes", cfg: SLOConfig{PDDP95MaxMS: int64Ptr(1500)}, row: row,
			status: SLOStatusMet, breaches: []string{}, insufficient: []string{}},
		{name: "asr below target breaches", cfg: SLOConfig{ASRTarget: floatPtr(0.51)}, row: row,
			status: SLOStatusBreached, breaches: []string{"asr"}, insufficient: []string{}},
		{name: "acd below target breaches", cfg: SLOConfig{ACDMinSeconds: int64Ptr(21)}, row: row,
			status: SLOStatusBreached, breaches: []string{"acd"}, insufficient: []string{}},
		{name: "pdd above target breaches", cfg: SLOConfig{PDDP95MaxMS: int64Ptr(1499)}, row: row,
			status: SLOStatusBreached, breaches: []string{"pdd_p95"}, insufficient: []string{}},
		{name: "asr zero is a present value that can breach", cfg: SLOConfig{ASRTarget: floatPtr(0.5)},
			row: QualityRow{ASR: floatPtr(0)}, status: SLOStatusBreached,
			breaches: []string{"asr"}, insufficient: []string{}},
		{name: "absent asr is insufficient", cfg: SLOConfig{ASRTarget: floatPtr(0.5)},
			row: without(func(r *QualityRow) { r.ASR = nil }), status: SLOStatusInsufficientData,
			breaches: []string{}, insufficient: []string{"asr"}},
		{name: "absent acd is insufficient", cfg: SLOConfig{ACDMinSeconds: int64Ptr(1)},
			row: without(func(r *QualityRow) { r.ACDSeconds = nil }), status: SLOStatusInsufficientData,
			breaches: []string{}, insufficient: []string{"acd"}},
		{name: "absent pdd p95 is insufficient", cfg: SLOConfig{PDDP95MaxMS: int64Ptr(1)},
			row: without(func(r *QualityRow) { r.PDDP95MS = nil }), status: SLOStatusInsufficientData,
			breaches: []string{}, insufficient: []string{"pdd_p95"}},
		{name: "passing target plus insufficient target is insufficient_data",
			cfg: SLOConfig{ASRTarget: floatPtr(0.5), ACDMinSeconds: int64Ptr(10), PDDP95MaxMS: int64Ptr(1)},
			row: without(func(r *QualityRow) { r.PDDP95MS = nil }), status: SLOStatusInsufficientData,
			breaches: []string{}, insufficient: []string{"pdd_p95"}},
		{name: "a breach outranks insufficient data",
			cfg: SLOConfig{ASRTarget: floatPtr(0.6), ACDMinSeconds: int64Ptr(1), PDDP95MaxMS: int64Ptr(1000)},
			row: without(func(r *QualityRow) { r.ACDSeconds = nil }), status: SLOStatusBreached,
			breaches: []string{"asr", "pdd_p95"}, insufficient: []string{"acd"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := evaluateSLO(c.cfg, c.row)
			if got.Status != c.status {
				t.Fatalf("status = %q, want %q", got.Status, c.status)
			}
			if !reflect.DeepEqual(got.Breaches, c.breaches) {
				t.Fatalf("breaches = %v, want %v", got.Breaches, c.breaches)
			}
			if !reflect.DeepEqual(got.Insufficient, c.insufficient) {
				t.Fatalf("insufficient = %v, want %v", got.Insufficient, c.insufficient)
			}
		})
	}
}
