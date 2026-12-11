package main

import (
	"context"
	"errors"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "omnifoni/mnogateway/gen/mnogatewaypb"
)

func fnoToPB(op fnoOperationJSON) *pb.FNOOperation {
	return &pb.FNOOperation{
		RequestId: op.RequestID, FnoCode: op.FNOCode, Operation: op.Operation,
		IdempotencyKey: op.IdempotencyKey, SubjectId: op.SubjectID, State: op.State,
		AttemptCount: op.AttemptCount, ExternalRef: op.ExternalRef, LastError: op.LastError,
		NextAttemptAtMs: op.NextAttemptAtMs, CreatedAtMs: op.CreatedAtMs, UpdatedAtMs: op.UpdatedAtMs,
	}
}

// SubmitFNOOperation is the service-to-service entry point: catalogue dispatches
// fixed-access provisioning and lifecycle commands here with a stable key.
func (s *gatewayServer) SubmitFNOOperation(ctx context.Context, in *pb.FNOOperationRequest) (*pb.FNOOperationResponse, error) {
	op, replayed, err := enqueueFNO(ctx, s.pool, s.fno,
		strings.ToLower(strings.TrimSpace(in.GetFnoCode())), in.GetOperation(),
		in.GetIdempotencyKey(), in.GetSubjectId(), in.GetPayloadJson())
	if err != nil {
		var rejected *fnoSubmitError
		if errors.As(err, &rejected) {
			code := codes.InvalidArgument
			if rejected.status == 409 {
				code = codes.AlreadyExists
			}
			return nil, status.Error(code, rejected.msg)
		}
		return nil, status.Error(codes.Internal, "enqueue fno operation failed")
	}
	return &pb.FNOOperationResponse{Operation: fnoToPB(op), Replayed: replayed}, nil
}
