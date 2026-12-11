-- Per-tenant QoS SLO overrides for the call-quality report. A row replaces the
-- process-wide default for each field it sets; NULL means "inherit the process
-- default". The CHECKs mirror the boot-time env validation.
CREATE TABLE IF NOT EXISTS qos_slo_targets (
  tenant_id       text PRIMARY KEY,
  asr             double precision CHECK (asr IS NULL OR (asr > 0 AND asr <= 1)),
  acd_min_seconds bigint CHECK (acd_min_seconds IS NULL OR acd_min_seconds > 0),
  pdd_p95_max_ms  bigint CHECK (pdd_p95_max_ms IS NULL OR pdd_p95_max_ms > 0),
  updated_by      text NOT NULL,
  updated_at      timestamptz NOT NULL DEFAULT now()
);
