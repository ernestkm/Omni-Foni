package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// FNO operations accepted by the fixed-access gateway.
var fnoOperations = map[string]bool{
	"check_coverage": true, "reserve_line": true, "provision_service": true,
	"modify_profile": true, "suspend_service": true, "resume_service": true,
	"cease_service": true, "query_diagnostics": true, "ingest_usage_feed": true,
}

type FNOOperationRequest struct {
	FNO            string
	Operation      string
	IdempotencyKey string
	SubjectID      string
	Payload        map[string]any
}

type FNOAdapterResult struct {
	Status      string // completed | accepted | rejected
	ExternalRef string
	Detail      string
}

// FNOUsage is one fixed-access usage record from the operator feed.
type FNOUsage struct {
	CarrierEventID  string
	FNO             string
	CircuitID       string
	RecordType      string
	BytesUp         int64
	BytesDown       int64
	DurationSeconds int64
	SessionID       string
	StartedAt       time.Time
}

// FNOAdapter is the fibre-network-operator contract. Real adapters speak the
// operator's HTTP/SOAP API; the reference mock simulates SA FNO behaviour.
type FNOAdapter interface {
	CheckCoverage(ctx context.Context, req FNOOperationRequest) (FNOAdapterResult, error)
	ReserveLine(ctx context.Context, req FNOOperationRequest) (FNOAdapterResult, error)
	ProvisionService(ctx context.Context, req FNOOperationRequest) (FNOAdapterResult, error)
	ModifyProfile(ctx context.Context, req FNOOperationRequest) (FNOAdapterResult, error)
	SuspendService(ctx context.Context, req FNOOperationRequest) (FNOAdapterResult, error)
	ResumeService(ctx context.Context, req FNOOperationRequest) (FNOAdapterResult, error)
	CeaseService(ctx context.Context, req FNOOperationRequest) (FNOAdapterResult, error)
	QueryDiagnostics(ctx context.Context, req FNOOperationRequest) (FNOAdapterResult, error)
	IngestUsageFeed(ctx context.Context, fno string, limit int) (records []FNOUsage, droppedBatches int, err error)
}

func invokeFNO(ctx context.Context, adapter FNOAdapter, req FNOOperationRequest) (FNOAdapterResult, error) {
	switch req.Operation {
	case "check_coverage":
		return adapter.CheckCoverage(ctx, req)
	case "reserve_line":
		return adapter.ReserveLine(ctx, req)
	case "provision_service":
		return adapter.ProvisionService(ctx, req)
	case "modify_profile":
		return adapter.ModifyProfile(ctx, req)
	case "suspend_service":
		return adapter.SuspendService(ctx, req)
	case "resume_service":
		return adapter.ResumeService(ctx, req)
	case "cease_service":
		return adapter.CeaseService(ctx, req)
	case "query_diagnostics":
		return adapter.QueryDiagnostics(ctx, req)
	}
	return FNOAdapterResult{}, permanentError("invalid", "unknown operation "+req.Operation)
}

// mockFNOAdapter simulates a South African FNO: transient failures, an async
// order callback, profile updates and a pageable IPDR feed.
type mockFNOAdapter struct {
	mu       sync.Mutex
	cfg      mockConfig
	attempts map[string]int
	cursor   map[string]int
	dropped  map[int]bool
}

func newMockFNOAdapter(cfg mockConfig) *mockFNOAdapter {
	return &mockFNOAdapter{
		cfg: cfg, attempts: map[string]int{}, cursor: map[string]int{}, dropped: map[int]bool{},
	}
}

func (m *mockFNOAdapter) op(req FNOOperationRequest) (FNOAdapterResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.attempts[req.IdempotencyKey]++
	if m.attempts[req.IdempotencyKey] <= m.cfg.FailAttempts {
		return FNOAdapterResult{}, retryableError("unavailable", "fno temporarily unavailable")
	}
	ref := "fno-" + shortHash(req.FNO+"|"+req.IdempotencyKey)
	if m.cfg.CallbackDelayMS > 0 {
		return FNOAdapterResult{Status: "accepted", ExternalRef: ref}, nil
	}
	return FNOAdapterResult{Status: "completed", ExternalRef: ref}, nil
}

func (m *mockFNOAdapter) CheckCoverage(_ context.Context, req FNOOperationRequest) (FNOAdapterResult, error) {
	return m.op(req)
}
func (m *mockFNOAdapter) ReserveLine(_ context.Context, req FNOOperationRequest) (FNOAdapterResult, error) {
	return m.op(req)
}
func (m *mockFNOAdapter) ProvisionService(_ context.Context, req FNOOperationRequest) (FNOAdapterResult, error) {
	return m.op(req)
}
func (m *mockFNOAdapter) ModifyProfile(_ context.Context, req FNOOperationRequest) (FNOAdapterResult, error) {
	return m.op(req)
}
func (m *mockFNOAdapter) SuspendService(_ context.Context, req FNOOperationRequest) (FNOAdapterResult, error) {
	return m.op(req)
}
func (m *mockFNOAdapter) ResumeService(_ context.Context, req FNOOperationRequest) (FNOAdapterResult, error) {
	return m.op(req)
}
func (m *mockFNOAdapter) CeaseService(_ context.Context, req FNOOperationRequest) (FNOAdapterResult, error) {
	return m.op(req)
}
func (m *mockFNOAdapter) QueryDiagnostics(_ context.Context, req FNOOperationRequest) (FNOAdapterResult, error) {
	return m.op(req)
}

// IngestUsageFeed returns the next page of IPDR records; every drop_every-th
// batch is lost on its first fetch and recovered on the retry.
func (m *mockFNOAdapter) IngestUsageFeed(_ context.Context, fno string, limit int) ([]FNOUsage, int, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	batch := m.cfg.CDRBatchSize
	if batch <= 0 {
		batch = 10
	}
	start := m.cursor[fno]
	batchIdx := start / batch
	if m.cfg.CDRDropEvery > 0 && batchIdx%m.cfg.CDRDropEvery == 0 && !m.dropped[batchIdx] {
		m.dropped[batchIdx] = true
		return nil, 1, nil
	}
	out := make([]FNOUsage, 0, limit)
	for i := 0; i < limit; i++ {
		seq := start + i
		out = append(out, FNOUsage{
			CarrierEventID:  fmt.Sprintf("%s-ipdr-%d", fno, seq),
			FNO:             fno,
			CircuitID:       fmt.Sprintf("%s-circuit-%04d", fno, seq%100),
			RecordType:      "ipdr",
			BytesUp:         int64(seq * 120),
			BytesDown:       int64(seq * 800),
			DurationSeconds: int64(seq % 3600),
			SessionID:       fmt.Sprintf("session-%d", seq),
			StartedAt:       time.Unix(1700000000+int64(seq), 0).UTC(),
		})
	}
	m.cursor[fno] = start + limit
	return out, 0, nil
}

// fnoRegistry is the runtime set of enabled FNO adapters, loaded at boot.
type fnoRegistry struct {
	mu       sync.RWMutex
	adapters map[string]FNOAdapter
	kinds    map[string]string
	enabled  map[string]bool
}

func loadFNORegistry(ctx context.Context, pool *pgxpool.Pool) (*fnoRegistry, error) {
	rows, err := pool.Query(ctx,
		`SELECT fno_code, adapter_kind, enabled, config FROM fno_adapters ORDER BY fno_code`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	reg := &fnoRegistry{
		adapters: map[string]FNOAdapter{}, kinds: map[string]string{}, enabled: map[string]bool{},
	}
	for rows.Next() {
		var code, kind string
		var enabled bool
		var config []byte
		if err := rows.Scan(&code, &kind, &enabled, &config); err != nil {
			return nil, err
		}
		reg.kinds[code], reg.enabled[code] = kind, enabled
		if !enabled {
			continue
		}
		switch kind {
		case "mock_sa_fno":
			reg.adapters[code] = newMockFNOAdapter(parseMockConfig(config))
		default:
			slog.Warn("unknown fno adapter kind, skipping", "fno_code", code, "adapter_kind", kind)
		}
	}
	return reg, rows.Err()
}

func (r *fnoRegistry) get(fno string) (FNOAdapter, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.adapters[fno]
	return a, ok
}

func (r *fnoRegistry) info() (kinds map[string]string, enabled map[string]bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	kinds = map[string]string{}
	enabled = map[string]bool{}
	for k, v := range r.kinds {
		kinds[k] = v
	}
	for k, v := range r.enabled {
		enabled[k] = v
	}
	return kinds, enabled
}
