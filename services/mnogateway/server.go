package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "omnifoni/mnogateway/gen/mnogatewaypb"
)

type gatewayServer struct {
	pb.UnimplementedMNOGatewayServer
	pool     *pgxpool.Pool
	registry *adapterRegistry
	fno      *fnoRegistry
	breakers *breakerSet
}

const operationColumns = `request_id::text, mno_code, operation, idempotency_key, subject_id,
	state, attempt_count, COALESCE(external_ref, ''), COALESCE(last_error, ''),
	next_attempt_at, created_at, updated_at`

func scanOperation(row pgx.Row) (*pb.Operation, error) {
	var op pb.Operation
	var next, created, updated time.Time
	err := row.Scan(&op.RequestId, &op.MnoCode, &op.Operation, &op.IdempotencyKey,
		&op.SubjectId, &op.State, &op.AttemptCount, &op.ExternalRef, &op.LastError,
		&next, &created, &updated)
	if err != nil {
		return nil, err
	}
	op.NextAttemptAtMs, op.CreatedAtMs, op.UpdatedAtMs = next.UnixMilli(), created.UnixMilli(), updated.UnixMilli()
	return &op, nil
}

func (s *gatewayServer) getOperation(ctx context.Context, id string) (*pb.Operation, error) {
	return scanOperation(s.pool.QueryRow(ctx,
		`SELECT `+operationColumns+` FROM mno_requests WHERE request_id = $1::uuid`, id))
}

func operationHash(mno, operation, subject, payload string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{mno, operation, subject, payload}, "|")))
	return hex.EncodeToString(sum[:])
}

func (s *gatewayServer) SubmitOperation(ctx context.Context, in *pb.SubmitOperationRequest) (*pb.SubmitOperationResponse, error) {
	mno := strings.TrimSpace(in.GetMnoCode())
	if _, ok := s.registry.get(mno); !ok {
		return nil, status.Errorf(codes.InvalidArgument, "unknown or disabled mno_code %q", mno)
	}
	if !operations[in.GetOperation()] {
		return nil, status.Errorf(codes.InvalidArgument, "unknown operation %q", in.GetOperation())
	}
	key := strings.TrimSpace(in.GetIdempotencyKey())
	if key == "" || len(key) > 200 {
		return nil, status.Error(codes.InvalidArgument, "idempotency_key is required (max 200 chars)")
	}
	payload := strings.TrimSpace(in.GetPayloadJson())
	if payload == "" {
		payload = "{}"
	}
	if !json.Valid([]byte(payload)) {
		return nil, status.Error(codes.InvalidArgument, "payload_json must be valid JSON")
	}
	subject := strings.TrimSpace(in.GetSubjectId())
	hash := operationHash(mno, in.GetOperation(), subject, payload)

	var existingID, existingHash string
	err := s.pool.QueryRow(ctx,
		`SELECT request_id::text, request_hash FROM mno_requests WHERE mno_code = $1 AND idempotency_key = $2`,
		mno, key).Scan(&existingID, &existingHash)
	if err == nil {
		if existingHash != hash {
			return nil, status.Error(codes.AlreadyExists, "idempotency key already used with a different payload")
		}
		op, err := s.getOperation(ctx, existingID)
		if err != nil {
			return nil, status.Error(codes.Internal, "read operation failed")
		}
		return &pb.SubmitOperationResponse{Operation: op, Replayed: true}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, status.Error(codes.Internal, "read idempotency record failed")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, status.Error(codes.Internal, "enqueue operation failed")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var id string
	err = tx.QueryRow(ctx,
		`INSERT INTO mno_requests (mno_code, operation, idempotency_key, request_hash, subject_id, payload)
		 VALUES ($1, $2, $3, $4, $5, $6::jsonb) RETURNING request_id::text`,
		mno, in.GetOperation(), key, hash, subject, payload).Scan(&id)
	if err != nil {
		var pgErr interface{ SQLState() string }
		if errors.As(err, &pgErr) && pgErr.SQLState() == "23505" {
			return nil, status.Error(codes.Aborted, "concurrent submission, retry")
		}
		return nil, status.Error(codes.Internal, "enqueue operation failed")
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO mno_request_events (request_id, from_state, to_state, actor)
		 VALUES ($1::uuid, NULL, 'queued', 'api')`, id); err != nil {
		return nil, status.Error(codes.Internal, "enqueue operation failed")
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, status.Error(codes.Internal, "enqueue operation failed")
	}
	op, err := s.getOperation(ctx, id)
	if err != nil {
		return nil, status.Error(codes.Internal, "read operation failed")
	}
	return &pb.SubmitOperationResponse{Operation: op}, nil
}

func (s *gatewayServer) GetOperation(ctx context.Context, in *pb.GetOperationRequest) (*pb.Operation, error) {
	op, err := s.getOperation(ctx, in.GetRequestId())
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, status.Error(codes.NotFound, "operation not found")
	}
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid request_id")
	}
	return op, nil
}

func encodeCursor(op *pb.Operation) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(op.CreatedAtMs, 10) + "|" + op.RequestId))
}

func decodeCursor(cursor string) (int64, string, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, "", false
	}
	parts := strings.SplitN(string(raw), "|", 2)
	if len(parts) != 2 {
		return 0, "", false
	}
	ms, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, "", false
	}
	return ms, parts[1], true
}

func (s *gatewayServer) ListOperations(ctx context.Context, in *pb.ListOperationsRequest) (*pb.ListOperationsResponse, error) {
	limit := int(in.GetLimit())
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	query := `SELECT ` + operationColumns + ` FROM mno_requests`
	clauses := []string{}
	args := []any{}
	if mno := strings.TrimSpace(in.GetMnoCode()); mno != "" {
		args = append(args, mno)
		clauses = append(clauses, "mno_code = $"+strconv.Itoa(len(args)))
	}
	if state := strings.TrimSpace(in.GetState()); state != "" {
		switch state {
		case "queued", "in_flight", "awaiting_callback", "succeeded", "failed", "dead":
		default:
			return nil, status.Error(codes.InvalidArgument, "invalid state")
		}
		args = append(args, state)
		clauses = append(clauses, "state = $"+strconv.Itoa(len(args)))
	}
	if in.GetCursor() != "" {
		ms, id, ok := decodeCursor(in.GetCursor())
		if !ok {
			return nil, status.Error(codes.InvalidArgument, "invalid cursor")
		}
		args = append(args, ms, id)
		clauses = append(clauses, "(created_at, request_id) < (to_timestamp($"+strconv.Itoa(len(args)-1)+` / 1000.0), $`+strconv.Itoa(len(args))+`::uuid)`)
	}
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, " AND ")
	}
	args = append(args, limit+1)
	query += ` ORDER BY created_at DESC, request_id DESC LIMIT $` + strconv.Itoa(len(args))
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, status.Error(codes.Internal, "list operations failed")
	}
	defer rows.Close()
	out := &pb.ListOperationsResponse{Operations: []*pb.Operation{}}
	for rows.Next() {
		op, err := scanOperation(rows)
		if err != nil {
			return nil, status.Error(codes.Internal, "list operations failed")
		}
		out.Operations = append(out.Operations, op)
	}
	if err := rows.Err(); err != nil {
		return nil, status.Error(codes.Internal, "list operations failed")
	}
	if len(out.Operations) > limit {
		out.Operations = out.Operations[:limit]
		out.NextCursor = encodeCursor(out.Operations[limit-1])
	}
	return out, nil
}

func (s *gatewayServer) IngestCallback(ctx context.Context, in *pb.IngestCallbackRequest) (*pb.IngestCallbackResponse, error) {
	mno := strings.TrimSpace(in.GetMnoCode())
	ref := strings.TrimSpace(in.GetExternalRef())
	cbStatus := in.GetStatus()
	if mno == "" || ref == "" || (cbStatus != "completed" && cbStatus != "rejected") {
		return nil, status.Error(codes.InvalidArgument, "mno_code, external_ref and status(completed|rejected) required")
	}
	payload := in.GetPayloadJson()
	if payload == "" {
		payload = "{}"
	}
	if !json.Valid([]byte(payload)) {
		return nil, status.Error(codes.InvalidArgument, "payload_json must be valid JSON")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, status.Error(codes.Internal, "ingest callback failed")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	tag, err := tx.Exec(ctx,
		`INSERT INTO mno_callbacks (mno_code, external_ref, status, detail, payload)
		 VALUES ($1, $2, $3, $4, $5::jsonb) ON CONFLICT DO NOTHING`,
		mno, ref, cbStatus, in.GetDetail(), payload)
	if err != nil {
		return nil, status.Error(codes.Internal, "ingest callback failed")
	}
	var requestID string
	err = tx.QueryRow(ctx,
		`SELECT request_id::text FROM mno_requests WHERE mno_code = $1 AND external_ref = $2
		 ORDER BY created_at DESC LIMIT 1`, mno, ref).Scan(&requestID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, status.Error(codes.NotFound, "no operation for external_ref")
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "ingest callback failed")
	}
	duplicate := tag.RowsAffected() == 0
	if !duplicate {
		state := "succeeded"
		if cbStatus == "rejected" {
			state = "failed"
		}
		if _, err := tx.Exec(ctx,
			`UPDATE mno_requests SET state = $2, last_error = NULLIF($3, ''), updated_at = now()
			 WHERE request_id = $1::uuid`, requestID, state, in.GetDetail()); err != nil {
			return nil, status.Error(codes.Internal, "ingest callback failed")
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO mno_request_events (request_id, from_state, to_state, reason, actor)
			 VALUES ($1::uuid, 'awaiting_callback', $2, $3, 'callback')`,
			requestID, state, in.GetDetail()); err != nil {
			return nil, status.Error(codes.Internal, "ingest callback failed")
		}
		if _, err := tx.Exec(ctx, `UPDATE mno_callbacks SET request_id = $1::uuid WHERE mno_code = $2 AND external_ref = $3 AND status = $4`,
			requestID, mno, ref, cbStatus); err != nil {
			return nil, status.Error(codes.Internal, "ingest callback failed")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, status.Error(codes.Internal, "ingest callback failed")
	}
	op, err := s.getOperation(ctx, requestID)
	if err != nil {
		return nil, status.Error(codes.Internal, "read operation failed")
	}
	return &pb.IngestCallbackResponse{Operation: op, Duplicate: duplicate}, nil
}

func (s *gatewayServer) FetchUsage(ctx context.Context, in *pb.FetchUsageRequest) (*pb.FetchUsageResponse, error) {
	mno := strings.TrimSpace(in.GetMnoCode())
	adapter, ok := s.registry.get(mno)
	if !ok {
		return nil, status.Errorf(codes.NotFound, "unknown or disabled mno_code %q", mno)
	}
	records, dropped, err := adapter.FetchUsageFeed(ctx, mno, int(in.GetLimit()))
	if err != nil {
		return nil, status.Error(codes.Internal, "carrier usage feed failed")
	}
	out := &pb.FetchUsageResponse{DroppedBatches: int32(dropped), Records: []*pb.UsageRecord{}}
	for _, record := range records {
		// Exercise the adapter's parser round-trip so a real adapter's raw
		// payload handling is the same code path.
		raw, _ := json.Marshal(carrierCDRWire{
			CarrierEventID: record.CarrierEventID, MNO: record.MNO, MSISDN: record.MSISDN,
			IMSI: record.IMSI, ICCID: record.ICCID, RecordType: record.RecordType,
			BytesUp: record.BytesUp, BytesDown: record.BytesDown, SMSCount: record.SMSCount,
			DurationSeconds: record.DurationSeconds, APN: record.APN, CellID: record.CellID,
			StartedAtMS: record.StartedAt.UnixMilli(),
		})
		parsed, err := adapter.ParseCarrierCdr(ctx, raw)
		if err != nil {
			continue
		}
		if _, err := s.pool.Exec(ctx,
			`INSERT INTO mno_usage_records
			     (carrier_event_id, mno_code, msisdn, imsi, iccid, record_type, bytes_up, bytes_down,
			      sms_count, duration_seconds, apn, cell_id, started_at)
			 VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), NULLIF($5, ''), $6, $7, $8, $9, $10, $11, $12, $13)
			 ON CONFLICT (carrier_event_id) DO NOTHING`,
			parsed.CarrierEventID, parsed.MNO, parsed.MSISDN, parsed.IMSI, parsed.ICCID,
			parsed.RecordType, parsed.BytesUp, parsed.BytesDown, parsed.SMSCount,
			parsed.DurationSeconds, parsed.APN, parsed.CellID, parsed.StartedAt); err != nil {
			return nil, status.Error(codes.Internal, "store usage record failed")
		}
		out.Records = append(out.Records, &pb.UsageRecord{
			CarrierEventId: parsed.CarrierEventID, Msisdn: parsed.MSISDN, Imsi: parsed.IMSI,
			Iccid: parsed.ICCID, RecordType: parsed.RecordType, BytesUp: parsed.BytesUp,
			BytesDown: parsed.BytesDown, SmsCount: parsed.SMSCount,
			DurationSeconds: parsed.DurationSeconds, Apn: parsed.APN, CellId: parsed.CellID,
			StartedAtMs: parsed.StartedAt.UnixMilli(),
		})
	}
	return out, nil
}

func (s *gatewayServer) ListAdapters(context.Context, *pb.ListAdaptersRequest) (*pb.ListAdaptersResponse, error) {
	kinds, enabled := s.registry.info()
	states := s.breakers.states()
	out := &pb.ListAdaptersResponse{Adapters: []*pb.AdapterInfo{}}
	for mno, kind := range kinds {
		state := states[mno]
		if state == "" {
			state = "closed"
		}
		out.Adapters = append(out.Adapters, &pb.AdapterInfo{
			MnoCode: mno, AdapterKind: kind, Enabled: enabled[mno], CircuitState: state,
		})
	}
	return out, nil
}
