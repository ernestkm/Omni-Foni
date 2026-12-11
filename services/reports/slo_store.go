package main

import (
	"context"
	"time"
)

// QoSSLOTarget is one tenant's QoS SLO override. A nil field inherits the
// process-wide default; all three nil means there is nothing to override.
type QoSSLOTarget struct {
	TenantID      string
	ASR           *float64
	ACDMinSeconds *int64
	PDDP95MaxMS   *int64
	UpdatedBy     string
	UpdatedAt     time.Time
}

func (t QoSSLOTarget) empty() bool {
	return t.ASR == nil && t.ACDMinSeconds == nil && t.PDDP95MaxMS == nil
}

// GetQoSSLOTarget returns the tenant's stored overrides. pgx.ErrNoRows means
// the tenant has none and the process defaults apply.
func (s *SchedStore) GetQoSSLOTarget(ctx context.Context, tenantID string) (QoSSLOTarget, error) {
	var t QoSSLOTarget
	err := s.pool.QueryRow(ctx, `SELECT tenant_id, asr, acd_min_seconds, pdd_p95_max_ms,
		updated_by, updated_at FROM qos_slo_targets WHERE tenant_id = $1`, tenantID).
		Scan(&t.TenantID, &t.ASR, &t.ACDMinSeconds, &t.PDDP95MaxMS, &t.UpdatedBy, &t.UpdatedAt)
	return t, err
}

// UpsertQoSSLOTarget replaces the tenant's whole override row. updated_at is
// always the write time, never a caller-supplied value.
func (s *SchedStore) UpsertQoSSLOTarget(ctx context.Context, in QoSSLOTarget) (QoSSLOTarget, error) {
	var t QoSSLOTarget
	err := s.pool.QueryRow(ctx, `INSERT INTO qos_slo_targets
		(tenant_id, asr, acd_min_seconds, pdd_p95_max_ms, updated_by)
		VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (tenant_id) DO UPDATE SET
			asr = EXCLUDED.asr,
			acd_min_seconds = EXCLUDED.acd_min_seconds,
			pdd_p95_max_ms = EXCLUDED.pdd_p95_max_ms,
			updated_by = EXCLUDED.updated_by,
			updated_at = now()
		RETURNING tenant_id, asr, acd_min_seconds, pdd_p95_max_ms, updated_by, updated_at`,
		in.TenantID, in.ASR, in.ACDMinSeconds, in.PDDP95MaxMS, in.UpdatedBy).
		Scan(&t.TenantID, &t.ASR, &t.ACDMinSeconds, &t.PDDP95MaxMS, &t.UpdatedBy, &t.UpdatedAt)
	return t, err
}

// DeleteQoSSLOTarget removes the tenant row; deleting a missing row is fine.
func (s *SchedStore) DeleteQoSSLOTarget(ctx context.Context, tenantID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM qos_slo_targets WHERE tenant_id = $1`, tenantID)
	return err
}

// withOverrides merges a tenant override row over the process defaults,
// field by field. A nil row returns the defaults unchanged.
func (c SLOConfig) withOverrides(t *QoSSLOTarget) SLOConfig {
	if t == nil {
		return c
	}
	if t.ASR != nil {
		c.ASRTarget = t.ASR
	}
	if t.ACDMinSeconds != nil {
		c.ACDMinSeconds = t.ACDMinSeconds
	}
	if t.PDDP95MaxMS != nil {
		c.PDDP95MaxMS = t.PDDP95MaxMS
	}
	return c
}
