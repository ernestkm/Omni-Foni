package main

import (
	"fmt"
	"strconv"
)

// SLO evaluation statuses. They are stable wire values.
const (
	SLOStatusMet              = "met"
	SLOStatusBreached         = "breached"
	SLOStatusInsufficientData = "insufficient_data"
	SLOStatusNotConfigured    = "not_configured"
)

// Stable metric tokens used in breaches and insufficient.
const (
	SLOTokenASR    = "asr"
	SLOTokenACD    = "acd"
	SLOTokenPDDP95 = "pdd_p95"
)

// SLOConfig is the process-wide QoS target configuration. A nil pointer means
// that target is not configured; there are no hidden defaults.
type SLOConfig struct {
	ASRTarget     *float64
	ACDMinSeconds *int64
	PDDP95MaxMS   *int64
}

// SLOTargets is the wire view of SLOConfig.
type SLOTargets struct {
	ASR           *float64 `json:"asr"`
	ACDMinSeconds *int64   `json:"acd_min_seconds"`
	PDDP95MaxMS   *int64   `json:"pdd_p95_max_ms"`
}

// SloEvaluation is the per-row (and totals) SLO verdict. Breaches and
// Insufficient are always non-nil and follow the asr, acd, pdd_p95 order.
type SloEvaluation struct {
	Targets      SLOTargets `json:"targets"`
	Status       string     `json:"status"`
	Breaches     []string   `json:"breaches"`
	Insufficient []string   `json:"insufficient"`
}

// parseSLOConfig reads the optional QoS targets. An empty value means that
// target is not configured; malformed or out-of-range values fail boot.
func parseSLOConfig(getenv func(string) string) (SLOConfig, error) {
	var cfg SLOConfig
	if v := getenv("REPORTS_QOS_ASR_TARGET"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || !(f > 0 && f <= 1) {
			return SLOConfig{}, fmt.Errorf(
				"invalid REPORTS_QOS_ASR_TARGET %q: must be a ratio greater than 0 and at most 1", v)
		}
		cfg.ASRTarget = &f
	}
	if v := getenv("REPORTS_QOS_ACD_MIN_SECONDS"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return SLOConfig{}, fmt.Errorf(
				"invalid REPORTS_QOS_ACD_MIN_SECONDS %q: must be a positive integer", v)
		}
		cfg.ACDMinSeconds = &n
	}
	if v := getenv("REPORTS_QOS_PDD_P95_MAX_MS"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return SLOConfig{}, fmt.Errorf(
				"invalid REPORTS_QOS_PDD_P95_MAX_MS %q: must be a positive integer", v)
		}
		cfg.PDDP95MaxMS = &n
	}
	return cfg, nil
}

func (c SLOConfig) targets() SLOTargets {
	return SLOTargets{
		ASR:           c.ASRTarget,
		ACDMinSeconds: c.ACDMinSeconds,
		PDDP95MaxMS:   c.PDDP95MaxMS,
	}
}

func (c SLOConfig) configured() bool {
	return c.ASRTarget != nil || c.ACDMinSeconds != nil || c.PDDP95MaxMS != nil
}

// evaluateSLO compares one QoS row with the configured targets. A null metric
// is never a breach: it is reported as insufficient. ASR is a minimum, ACD a
// minimum mean and p95 PDD a maximum; exact boundaries pass.
func evaluateSLO(cfg SLOConfig, r QualityRow) SloEvaluation {
	e := SloEvaluation{
		Targets:      cfg.targets(),
		Breaches:     []string{},
		Insufficient: []string{},
	}
	if cfg.ASRTarget != nil {
		switch {
		case r.ASR == nil:
			e.Insufficient = append(e.Insufficient, SLOTokenASR)
		case *r.ASR < *cfg.ASRTarget:
			e.Breaches = append(e.Breaches, SLOTokenASR)
		}
	}
	if cfg.ACDMinSeconds != nil {
		switch {
		case r.ACDSeconds == nil:
			e.Insufficient = append(e.Insufficient, SLOTokenACD)
		case *r.ACDSeconds < float64(*cfg.ACDMinSeconds):
			e.Breaches = append(e.Breaches, SLOTokenACD)
		}
	}
	if cfg.PDDP95MaxMS != nil {
		switch {
		case r.PDDP95MS == nil:
			e.Insufficient = append(e.Insufficient, SLOTokenPDDP95)
		case *r.PDDP95MS > *cfg.PDDP95MaxMS:
			e.Breaches = append(e.Breaches, SLOTokenPDDP95)
		}
	}
	switch {
	case !cfg.configured():
		e.Status = SLOStatusNotConfigured
	case len(e.Breaches) > 0:
		e.Status = SLOStatusBreached
	case len(e.Insufficient) > 0:
		e.Status = SLOStatusInsufficientData
	default:
		e.Status = SLOStatusMet
	}
	return e
}
