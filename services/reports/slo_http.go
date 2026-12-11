package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

// qosSLOTargetBody is a full replacement of one tenant's overrides. Omitted and
// null fields both mean "inherit the process default", so PUT is idempotent and
// an all-null body removes the row.
type qosSLOTargetBody struct {
	ASR           *float64 `json:"asr"`
	ACDMinSeconds *int64   `json:"acd_min_seconds"`
	PDDP95MaxMS   *int64   `json:"pdd_p95_max_ms"`
}

// qosSLOView reports the process defaults, the tenant's stored overrides (null
// when it has none) and the effective merged targets used by the report.
type qosSLOView struct {
	TenantID  string      `json:"tenant_id"`
	Defaults  SLOTargets  `json:"defaults"`
	Overrides *SLOTargets `json:"overrides"`
	Effective SLOTargets  `json:"effective"`
	UpdatedBy *string     `json:"updated_by"`
	UpdatedAt *string     `json:"updated_at"`
}

func (h *httpServer) requireSLOStore(w http.ResponseWriter) bool {
	if h.sloStore == nil {
		writeErr(w, http.StatusServiceUnavailable, "slo_unavailable")
		return false
	}
	return true
}

// sloScope resolves the tenant whose targets the caller may see: admins pass
// tenant_id explicitly, resellers and plain users are pinned to their own
// tenant, mirroring the other reports routes.
func (h *httpServer) sloScope(w http.ResponseWriter, r *http.Request) (string, meResponse, bool) {
	token, ok := bearer(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return "", meResponse{}, false
	}
	me, code, err := h.auth.Me(r.Context(), token)
	if err != nil {
		writeErr(w, code, err.Error())
		return "", meResponse{}, false
	}
	tenant := me.TenantID
	if me.Role == "admin" {
		tenant = r.URL.Query().Get("tenant_id")
	}
	if tenant == "" {
		writeErr(w, http.StatusBadRequest, "tenant_id required")
		return "", meResponse{}, false
	}
	return tenant, me, true
}

func (h *httpServer) sloView(ctx context.Context, tenant string) (qosSLOView, error) {
	view := qosSLOView{TenantID: tenant, Defaults: h.slo.targets()}
	view.Effective = view.Defaults
	if h.sloStore == nil {
		return view, nil
	}
	t, err := h.sloStore.GetQoSSLOTarget(ctx, tenant)
	if errors.Is(err, pgx.ErrNoRows) {
		return view, nil
	}
	if err != nil {
		return qosSLOView{}, err
	}
	overrides := SLOTargets{ASR: t.ASR, ACDMinSeconds: t.ACDMinSeconds, PDDP95MaxMS: t.PDDP95MaxMS}
	view.Overrides = &overrides
	view.Effective = h.slo.withOverrides(&t).targets()
	updatedBy := t.UpdatedBy
	updatedAt := t.UpdatedAt.UTC().Format(time.RFC3339)
	view.UpdatedBy = &updatedBy
	view.UpdatedAt = &updatedAt
	return view, nil
}

// GetQoSSLOTargets serves GET /qos-slo-targets for the caller's tenant.
func (h *httpServer) GetQoSSLOTargets(w http.ResponseWriter, r *http.Request) {
	if !h.requireSLOStore(w) {
		return
	}
	tenant, _, ok := h.sloScope(w, r)
	if !ok {
		return
	}
	view, err := h.sloView(r.Context(), tenant)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "slo_unavailable")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// PutQoSSLOTargets serves PUT /qos-slo-targets (admin only). It replaces the
// tenant's overrides; an all-null body removes the row.
func (h *httpServer) PutQoSSLOTargets(w http.ResponseWriter, r *http.Request) {
	if !h.requireSLOStore(w) {
		return
	}
	tenant, me, ok := h.sloScope(w, r)
	if !ok {
		return
	}
	if me.Role != "admin" {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	var body qosSLOTargetBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	if body.ASR != nil && !(*body.ASR > 0 && *body.ASR <= 1) {
		writeErr(w, http.StatusBadRequest, "asr must be greater than 0 and at most 1")
		return
	}
	if body.ACDMinSeconds != nil && *body.ACDMinSeconds <= 0 {
		writeErr(w, http.StatusBadRequest, "acd_min_seconds must be a positive integer")
		return
	}
	if body.PDDP95MaxMS != nil && *body.PDDP95MaxMS <= 0 {
		writeErr(w, http.StatusBadRequest, "pdd_p95_max_ms must be a positive integer")
		return
	}
	in := QoSSLOTarget{
		TenantID: tenant, ASR: body.ASR, ACDMinSeconds: body.ACDMinSeconds,
		PDDP95MaxMS: body.PDDP95MaxMS, UpdatedBy: me.UserID,
	}
	if in.empty() {
		if err := h.sloStore.DeleteQoSSLOTarget(r.Context(), tenant); err != nil {
			writeErr(w, http.StatusServiceUnavailable, "slo_unavailable")
			return
		}
	} else if _, err := h.sloStore.UpsertQoSSLOTarget(r.Context(), in); err != nil {
		writeErr(w, http.StatusServiceUnavailable, "slo_unavailable")
		return
	}
	view, err := h.sloView(r.Context(), tenant)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "slo_unavailable")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// DeleteQoSSLOTargets serves DELETE /qos-slo-targets (admin only). Deleting a
// tenant with no row still answers 204.
func (h *httpServer) DeleteQoSSLOTargets(w http.ResponseWriter, r *http.Request) {
	if !h.requireSLOStore(w) {
		return
	}
	tenant, me, ok := h.sloScope(w, r)
	if !ok {
		return
	}
	if me.Role != "admin" {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	if err := h.sloStore.DeleteQoSSLOTarget(r.Context(), tenant); err != nil {
		writeErr(w, http.StatusServiceUnavailable, "slo_unavailable")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// sloFor resolves the effective QoS targets for a tenant: stored overrides when
// present, otherwise the process defaults.
func (h *httpServer) sloFor(ctx context.Context, tenant string) (SLOConfig, error) {
	if h.sloStore == nil || tenant == "" {
		return h.slo, nil
	}
	t, err := h.sloStore.GetQoSSLOTarget(ctx, tenant)
	if errors.Is(err, pgx.ErrNoRows) {
		return h.slo, nil
	}
	if err != nil {
		return SLOConfig{}, err
	}
	return h.slo.withOverrides(&t), nil
}

// effectiveSLO is the report-path resolver: a target-store outage must not take
// the call-quality report down, so it logs and falls back to the process
// defaults. Write endpoints surface the failure instead.
func (h *httpServer) effectiveSLO(ctx context.Context, tenant string) SLOConfig {
	cfg, err := h.sloFor(ctx, tenant)
	if err != nil {
		slog.WarnContext(ctx, "qos slo target lookup failed; using process defaults",
			"tenant", tenant, "err", err)
		return h.slo
	}
	return cfg
}
