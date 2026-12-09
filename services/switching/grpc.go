package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "omnifoni/switching/gen/switchingpb"
)

// switchingServer adapts the Registry to the gRPC service.
type switchingServer struct {
	pb.UnimplementedSwitchingServer
	reg *Registry
	cc  *grpc.ClientConn
}

// validStopReasons is the terminal reason contract shared with mediation. The
// OCS paths emit the first three; the SIP edge emits the rest. Empty means
// normal for existing callers.
var validStopReasons = map[string]bool{
	"": true, "normal": true, "balance_exhausted": true, "ocs_unavailable": true,
	"cancelled": true, "no_answer": true, "busy": true, "failed": true,
}

func validateStopReason(reason string) error {
	if !validStopReasons[reason] {
		return fmt.Errorf("invalid stop reason %q", reason)
	}
	return nil
}

func validateAnswerState(state pb.AnswerState) error {
	switch state {
	case pb.AnswerState_ANSWER_UNKNOWN, pb.AnswerState_ANSWERED, pb.AnswerState_UNANSWERED:
		return nil
	}
	return fmt.Errorf("invalid answer state %d", state)
}

// parseAnswerState maps the HTTP string form onto the enum; empty means
// unknown, which preserves the registry's current state.
func parseAnswerState(s string) (pb.AnswerState, error) {
	switch s {
	case "", "unknown":
		return pb.AnswerState_ANSWER_UNKNOWN, nil
	case "answered":
		return pb.AnswerState_ANSWERED, nil
	case "unanswered":
		return pb.AnswerState_UNANSWERED, nil
	}
	return pb.AnswerState_ANSWER_UNKNOWN, fmt.Errorf("invalid answer_state %q", s)
}

func (s *switchingServer) StartCall(ctx context.Context, req *pb.StartCallRequest) (*pb.StartCallResponse, error) {
	return s.reg.StartCall(ctx, s.cc, req)
}

func (s *switchingServer) AnswerCall(ctx context.Context, req *pb.AnswerCallRequest) (*pb.AnswerCallResponse, error) {
	ctx, span := otel.Tracer("omnifoni/switching").Start(ctx, "switching.answer_call",
		trace.WithAttributes(attribute.String("call_id", req.GetCallId())))
	defer span.End()
	_ = ctx

	ms := req.GetAnsweredAtMs()
	if ms < 0 {
		return nil, status.Error(codes.InvalidArgument, "answered_at_ms must not be negative")
	}
	var at time.Time
	if ms > 0 {
		at = time.UnixMilli(ms)
	}
	answered, already, err := s.reg.AnswerCall(req.GetCallId(), at)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &pb.AnswerCallResponse{Answered: answered, AlreadyAnswered: already}, nil
}

func (s *switchingServer) StopCall(ctx context.Context, req *pb.StopCallRequest) (*pb.StopCallResponse, error) {
	ctx, span := otel.Tracer("omnifoni/switching").Start(ctx, "switching.stop_call",
		trace.WithAttributes(attribute.String("call_id", req.GetCallId())))
	defer span.End()
	_ = ctx

	if err := validateStopReason(req.GetReason()); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := validateAnswerState(req.GetAnswerState()); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &pb.StopCallResponse{
		Stopped: s.reg.StopCallWithOutcome(req.GetCallId(), req.GetReason(), req.GetAnswerState()),
	}, nil
}

func (s *switchingServer) CallEvents(req *pb.CallEventsRequest, stream pb.Switching_CallEventsServer) error {
	s.reg.mu.Lock()
	c := s.reg.calls[req.GetCallId()]
	s.reg.mu.Unlock()
	if c == nil {
		return io.EOF // unknown or already-finished call
	}
	return c.Stream(func(ev *pb.CallEvent) error {
		return stream.Send(ev)
	})
}

func (s *switchingServer) ListLiveCalls(ctx context.Context, req *pb.ListLiveCallsRequest) (*pb.ListLiveCallsResponse, error) {
	ctx, span := otel.Tracer("omnifoni/switching").Start(ctx, "switching.list_live_calls",
		trace.WithAttributes(attribute.Int("account_ids", len(req.GetAccountIds()))))
	defer span.End()
	_ = ctx

	snaps := s.reg.LiveCalls(req.GetAccountIds())
	resp := &pb.ListLiveCallsResponse{Calls: make([]*pb.LiveCall, 0, len(snaps))}
	now := time.Now()
	for _, c := range snaps {
		elapsed := int64(now.Sub(c.StartedAt).Seconds())
		if elapsed < 0 {
			elapsed = 0
		}
		resp.Calls = append(resp.Calls, &pb.LiveCall{
			CallId: c.CallID, SessionId: c.SessionID, AccountId: c.AccountID,
			Destination: c.Destination, Cli: c.CLI, TrunkId: c.TrunkID,
			StartedAtMs: c.StartedAt.UnixMilli(), ElapsedSeconds: elapsed,
			MaxSeconds: c.MaxSeconds, ChargedSeconds: c.ChargedSeconds,
		})
	}
	return resp, nil
}
