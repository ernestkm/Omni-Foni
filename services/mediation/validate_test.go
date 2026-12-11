package main

import (
	"testing"

	pb "omnifoni/mediation/gen/mediationpb"
)

const (
	answerTestStart = int64(1_000_000)
	answerTestEnd   = answerTestStart + 60_000
)

func answerTestCDR() *pb.CallCdr {
	return &pb.CallCdr{
		CallId:      "c1",
		AccountId:   "a1",
		StartedAtMs: answerTestStart,
		EndedAtMs:   answerTestEnd,
		EndReason:   "normal",
	}
}

type validateCase struct {
	name string
	c    *pb.CallCdr
	want string
}

func validateCases() []validateCase {
	cases := []validateCase{
		{"valid zero-second call", &pb.CallCdr{CallId: "c1", AccountId: "a1", EndReason: "normal"}, ""},
		{"missing call id", &pb.CallCdr{AccountId: "a1", EndReason: "normal"}, "missing_call_id"},
		{"missing account id", &pb.CallCdr{CallId: "c1", EndReason: "normal"}, "missing_account_id"},
		{"negative seconds", &pb.CallCdr{CallId: "c1", AccountId: "a1", ChargedSeconds: -1, EndReason: "normal"}, "negative_charged_seconds"},
		{"unknown reason", &pb.CallCdr{CallId: "c1", AccountId: "a1", EndReason: "weird"}, "unknown_end_reason"},
	}
	// Every terminal reason switching can publish is accepted.
	for _, reason := range []string{
		"normal", "balance_exhausted", "ocs_unavailable", "cancelled", "no_answer", "busy", "failed",
	} {
		c := answerTestCDR()
		c.EndReason = reason
		cases = append(cases, validateCase{"reason " + reason, c, ""})
	}

	answered := func(at int64) *pb.CallCdr {
		c := answerTestCDR()
		c.AnswerState = pb.AnswerState_ANSWERED
		c.AnsweredAtMs = at
		return c
	}
	unanswered := func(at int64) *pb.CallCdr {
		c := answerTestCDR()
		c.EndReason = "no_answer"
		c.AnswerState = pb.AnswerState_UNANSWERED
		c.AnsweredAtMs = at
		return c
	}
	badState := answerTestCDR()
	badState.AnswerState = pb.AnswerState(3)

	cases = append(cases,
		validateCase{"answered with timestamp", answered(answerTestStart + 1000), ""},
		validateCase{"answered at start boundary", answered(answerTestStart), ""},
		validateCase{"answered at end boundary", answered(answerTestEnd), ""},
		validateCase{"answered without timestamp", answered(0), "missing_answered_at"},
		validateCase{"answered with negative timestamp", answered(-1), "missing_answered_at"},
		validateCase{"answered before start", answered(answerTestStart - 1), "answered_at_out_of_range"},
		validateCase{"answered after end", answered(answerTestEnd + 1), "answered_at_out_of_range"},
		validateCase{"unanswered without timestamp", unanswered(0), ""},
		validateCase{"unanswered with timestamp", unanswered(answerTestStart + 1), "unexpected_answered_at"},
		validateCase{"unknown state with timestamp", &pb.CallCdr{
			CallId: "c1", AccountId: "a1", StartedAtMs: answerTestStart, EndedAtMs: answerTestEnd,
			EndReason: "normal", AnsweredAtMs: answerTestStart + 1,
		}, "unexpected_answered_at"},
		validateCase{"invalid answer state", badState, "unknown_answer_state"},
	)

	mobile := func(c *pb.CallCdr) *pb.CallCdr {
		c.CallId, c.AccountId, c.EndReason = "m1", "a1", "normal"
		c.Msisdn, c.MnoCode = "27821110000", "mtn"
		return c
	}
	cases = append(cases,
		validateCase{"mobile sms", mobile(&pb.CallCdr{ServiceType: "sms", SmsCount: 1, CarrierEventId: "evt-1"}), ""},
		validateCase{"mobile sms without count", mobile(&pb.CallCdr{ServiceType: "sms", CarrierEventId: "evt-2"}), "missing_sms_count"},
		validateCase{"mobile data", mobile(&pb.CallCdr{ServiceType: "data", BytesUp: 10, BytesDown: 20, CarrierEventId: "evt-3"}), ""},
		validateCase{"mobile data without volume", mobile(&pb.CallCdr{ServiceType: "data", CarrierEventId: "evt-4"}), "missing_data_volume"},
		validateCase{"mobile data negative bytes", mobile(&pb.CallCdr{ServiceType: "data", BytesUp: -1, BytesDown: 20, CarrierEventId: "evt-5"}), "negative_bytes"},
		validateCase{"fttx ipdr", mobile(&pb.CallCdr{ServiceType: "fttx", BytesUp: 10, BytesDown: 20, CarrierEventId: "evt-f1"}), ""},
		validateCase{"fttx without volume", mobile(&pb.CallCdr{ServiceType: "fttx", CarrierEventId: "evt-f2"}), "missing_data_volume"},
		validateCase{"fttx negative bytes", mobile(&pb.CallCdr{ServiceType: "fttx", BytesUp: -1, BytesDown: 20, CarrierEventId: "evt-f3"}), "negative_bytes"},
		validateCase{"mobile unknown type", mobile(&pb.CallCdr{ServiceType: "fax"}), "unknown_service_type"},
		validateCase{"carrier event without msisdn", &pb.CallCdr{CallId: "m2", AccountId: "a1", EndReason: "normal", CarrierEventId: "evt-6"}, "missing_msisdn"},
	)
	return cases
}

func TestValidate(t *testing.T) {
	for _, tc := range validateCases() {
		if got := Validate(tc.c); got != tc.want {
			t.Errorf("%s: Validate = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestOldCDRDecodesUnknown: protobuf zero-value answer fields from pre-slice
// records must decode as unknown and validate, never as answered/unanswered.
func TestOldCDRDecodesUnknown(t *testing.T) {
	old := &pb.CallCdr{CallId: "c-old", AccountId: "a1", EndReason: "normal"}
	if got := old.GetAnswerState(); got != pb.AnswerState_ANSWER_UNKNOWN {
		t.Fatalf("zero-value answer state = %v, want ANSWER_UNKNOWN", got)
	}
	if got := old.GetAnsweredAtMs(); got != 0 {
		t.Fatalf("zero-value answered_at_ms = %d, want 0", got)
	}
	if reason := Validate(old); reason != "" {
		t.Fatalf("old CDR rejected: %q", reason)
	}
}
