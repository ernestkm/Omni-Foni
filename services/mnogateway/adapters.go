package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Operation names accepted by the gateway.
var operations = map[string]bool{
	"allocate_number": true, "reserve_sim": true, "activate_subscriber": true,
	"suspend_subscriber": true, "deactivate_subscriber": true, "bar_service": true,
	"submit_mnp_port_in": true, "query_port_status": true,
}

type OperationRequest struct {
	MNO            string
	Operation      string
	IdempotencyKey string
	SubjectID      string
	Payload        map[string]any
}

type AdapterResult struct {
	Status      string // completed | accepted | rejected
	ExternalRef string
	Detail      string
}

// AdapterError distinguishes retryable carrier trouble from a permanent
// rejection. Only retryable errors are rescheduled.
type AdapterError struct {
	Code      string
	Retryable bool
	Message   string
}

func (e *AdapterError) Error() string { return e.Code + ": " + e.Message }

func retryableError(code, message string) error {
	return &AdapterError{Code: code, Retryable: true, Message: message}
}

func permanentError(code, message string) error {
	return &AdapterError{Code: code, Retryable: false, Message: message}
}

type CarrierCDR struct {
	CarrierEventID  string
	MNO             string
	MSISDN          string
	IMSI            string
	ICCID           string
	RecordType      string
	BytesUp         int64
	BytesDown       int64
	SMSCount        int32
	DurationSeconds int64
	APN             string
	CellID          string
	StartedAt       time.Time
}

// MNOAdapter is the host-carrier contract. A real adapter (HTTP/SOAP to the
// MNO) implements the same methods as the reference mock.
type MNOAdapter interface {
	AllocateNumber(ctx context.Context, req OperationRequest) (AdapterResult, error)
	ReserveSim(ctx context.Context, req OperationRequest) (AdapterResult, error)
	ActivateSubscriber(ctx context.Context, req OperationRequest) (AdapterResult, error)
	SuspendSubscriber(ctx context.Context, req OperationRequest) (AdapterResult, error)
	DeactivateSubscriber(ctx context.Context, req OperationRequest) (AdapterResult, error)
	BarService(ctx context.Context, req OperationRequest) (AdapterResult, error)
	SubmitMnpPortIn(ctx context.Context, req OperationRequest) (AdapterResult, error)
	QueryPortStatus(ctx context.Context, req OperationRequest) (AdapterResult, error)
	FetchUsageFeed(ctx context.Context, mno string, limit int) (records []CarrierCDR, droppedBatches int, err error)
	ParseCarrierCdr(ctx context.Context, raw []byte) (CarrierCDR, error)
}

func invoke(ctx context.Context, adapter MNOAdapter, req OperationRequest) (AdapterResult, error) {
	switch req.Operation {
	case "allocate_number":
		return adapter.AllocateNumber(ctx, req)
	case "reserve_sim":
		return adapter.ReserveSim(ctx, req)
	case "activate_subscriber":
		return adapter.ActivateSubscriber(ctx, req)
	case "suspend_subscriber":
		return adapter.SuspendSubscriber(ctx, req)
	case "deactivate_subscriber":
		return adapter.DeactivateSubscriber(ctx, req)
	case "bar_service":
		return adapter.BarService(ctx, req)
	case "submit_mnp_port_in":
		return adapter.SubmitMnpPortIn(ctx, req)
	case "query_port_status":
		return adapter.QueryPortStatus(ctx, req)
	}
	return AdapterResult{}, permanentError("invalid", "unknown operation "+req.Operation)
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// mockConfig drives the reference adapter's simulated carrier behaviour.
type mockConfig struct {
	FailAttempts       int `json:"fail_attempts"`
	RateLimitPerSecond int `json:"rate_limit_per_second"`
	CallbackDelayMS    int `json:"callback_delay_ms"`
	CDRBatchSize       int `json:"cdr_batch_size"`
	CDRDropEvery       int `json:"cdr_drop_every"`
}

func parseMockConfig(raw []byte) mockConfig {
	var cfg mockConfig
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &cfg)
	}
	return cfg
}

// mockAdapter simulates a South African host MNO: transient failures, a
// request rate limit, asynchronous callbacks and lossy CDR batches.
type mockAdapter struct {
	mu       sync.Mutex
	cfg      mockConfig
	attempts map[string]int
	hits     []time.Time
	cursor   map[string]int
	dropped  map[int]bool
	now      func() time.Time
}

func newMockAdapter(cfg mockConfig) *mockAdapter {
	return &mockAdapter{
		cfg: cfg, attempts: map[string]int{}, cursor: map[string]int{},
		dropped: map[int]bool{}, now: time.Now,
	}
}

func (m *mockAdapter) op(req OperationRequest) (AdapterResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if m.cfg.RateLimitPerSecond > 0 {
		cutoff := now.Add(-time.Second)
		kept := m.hits[:0]
		for _, hit := range m.hits {
			if hit.After(cutoff) {
				kept = append(kept, hit)
			}
		}
		m.hits = kept
		if len(m.hits) >= m.cfg.RateLimitPerSecond {
			return AdapterResult{}, retryableError("rate_limited", "carrier rate limit reached")
		}
		m.hits = append(m.hits, now)
	}
	m.attempts[req.IdempotencyKey]++
	if m.attempts[req.IdempotencyKey] <= m.cfg.FailAttempts {
		return AdapterResult{}, retryableError("unavailable", "carrier temporarily unavailable")
	}
	ref := "mock-" + shortHash(req.MNO+"|"+req.IdempotencyKey)
	if m.cfg.CallbackDelayMS > 0 {
		return AdapterResult{Status: "accepted", ExternalRef: ref}, nil
	}
	return AdapterResult{Status: "completed", ExternalRef: ref}, nil
}

func (m *mockAdapter) AllocateNumber(_ context.Context, req OperationRequest) (AdapterResult, error) {
	return m.op(req)
}
func (m *mockAdapter) ReserveSim(_ context.Context, req OperationRequest) (AdapterResult, error) {
	return m.op(req)
}
func (m *mockAdapter) ActivateSubscriber(_ context.Context, req OperationRequest) (AdapterResult, error) {
	return m.op(req)
}
func (m *mockAdapter) SuspendSubscriber(_ context.Context, req OperationRequest) (AdapterResult, error) {
	return m.op(req)
}
func (m *mockAdapter) DeactivateSubscriber(_ context.Context, req OperationRequest) (AdapterResult, error) {
	return m.op(req)
}
func (m *mockAdapter) BarService(_ context.Context, req OperationRequest) (AdapterResult, error) {
	return m.op(req)
}
func (m *mockAdapter) SubmitMnpPortIn(_ context.Context, req OperationRequest) (AdapterResult, error) {
	return m.op(req)
}
func (m *mockAdapter) QueryPortStatus(_ context.Context, req OperationRequest) (AdapterResult, error) {
	return m.op(req)
}

func (m *mockAdapter) record(mno string, seq int) CarrierCDR {
	kinds := []string{"voice", "sms", "data"}
	return CarrierCDR{
		CarrierEventID:  fmt.Sprintf("%s-%d", mno, seq),
		MNO:             mno,
		MSISDN:          fmt.Sprintf("2782%07d", seq),
		IMSI:            fmt.Sprintf("65501%010d", seq),
		ICCID:           fmt.Sprintf("8927%015d", seq),
		RecordType:      kinds[seq%len(kinds)],
		BytesUp:         int64(seq * 100),
		BytesDown:       int64(seq * 500),
		SMSCount:        int32(seq % 2),
		DurationSeconds: int64(seq % 60),
		APN:             "internet",
		CellID:          fmt.Sprintf("cell-%d", seq%10),
		StartedAt:       time.Unix(1700000000+int64(seq), 0).UTC(),
	}
}

// FetchUsageFeed returns the next page of the simulated carrier feed. Every
// drop_every-th batch is lost on its first fetch and recovered on the retry,
// which is why ingestion dedups by carrier event id.
func (m *mockAdapter) FetchUsageFeed(_ context.Context, mno string, limit int) ([]CarrierCDR, int, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	batch := m.cfg.CDRBatchSize
	if batch <= 0 {
		batch = 10
	}
	start := m.cursor[mno]
	batchIdx := start / batch
	if m.cfg.CDRDropEvery > 0 && batchIdx%m.cfg.CDRDropEvery == 0 && !m.dropped[batchIdx] {
		m.dropped[batchIdx] = true
		return nil, 1, nil
	}
	records := make([]CarrierCDR, 0, limit)
	for i := 0; i < limit; i++ {
		records = append(records, m.record(mno, start+i))
	}
	m.cursor[mno] = start + limit
	return records, 0, nil
}

type carrierCDRWire struct {
	CarrierEventID  string `json:"carrier_event_id"`
	MNO             string `json:"mno_code"`
	MSISDN          string `json:"msisdn"`
	IMSI            string `json:"imsi"`
	ICCID           string `json:"iccid"`
	RecordType      string `json:"record_type"`
	BytesUp         int64  `json:"bytes_up"`
	BytesDown       int64  `json:"bytes_down"`
	SMSCount        int32  `json:"sms_count"`
	DurationSeconds int64  `json:"duration_seconds"`
	APN             string `json:"apn"`
	CellID          string `json:"cell_id"`
	StartedAtMS     int64  `json:"started_at_ms"`
}

func (m *mockAdapter) ParseCarrierCdr(_ context.Context, raw []byte) (CarrierCDR, error) {
	var wire carrierCDRWire
	if err := json.Unmarshal(raw, &wire); err != nil {
		return CarrierCDR{}, permanentError("invalid_cdr", err.Error())
	}
	if wire.CarrierEventID == "" {
		return CarrierCDR{}, permanentError("invalid_cdr", "carrier_event_id is required")
	}
	return CarrierCDR{
		CarrierEventID: wire.CarrierEventID, MNO: wire.MNO, MSISDN: wire.MSISDN,
		IMSI: wire.IMSI, ICCID: wire.ICCID, RecordType: wire.RecordType,
		BytesUp: wire.BytesUp, BytesDown: wire.BytesDown, SMSCount: wire.SMSCount,
		DurationSeconds: wire.DurationSeconds, APN: wire.APN, CellID: wire.CellID,
		StartedAt: time.UnixMilli(wire.StartedAtMS).UTC(),
	}, nil
}

// adapterRegistry is the runtime set of enabled host-MNO adapters, loaded
// from mno_adapters at boot.
type adapterRegistry struct {
	mu       sync.RWMutex
	adapters map[string]MNOAdapter
	kinds    map[string]string
	enabled  map[string]bool
}

func loadRegistry(ctx context.Context, pool *pgxpool.Pool) (*adapterRegistry, error) {
	rows, err := pool.Query(ctx, `SELECT mno_code, adapter_kind, enabled, config FROM mno_adapters ORDER BY mno_code`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	reg := &adapterRegistry{
		adapters: map[string]MNOAdapter{}, kinds: map[string]string{}, enabled: map[string]bool{},
	}
	for rows.Next() {
		var mno, kind string
		var enabled bool
		var config []byte
		if err := rows.Scan(&mno, &kind, &enabled, &config); err != nil {
			return nil, err
		}
		reg.kinds[mno], reg.enabled[mno] = kind, enabled
		if !enabled {
			continue
		}
		switch kind {
		case "mock_sa_mno":
			reg.adapters[mno] = newMockAdapter(parseMockConfig(config))
		default:
			slog.Warn("unknown mno adapter kind, skipping", "mno_code", mno, "adapter_kind", kind)
		}
	}
	return reg, rows.Err()
}

func (r *adapterRegistry) get(mno string) (MNOAdapter, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.adapters[mno]
	return a, ok
}

func (r *adapterRegistry) info() (kinds map[string]string, enabled map[string]bool) {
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
