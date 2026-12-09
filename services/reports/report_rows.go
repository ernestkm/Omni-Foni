package main

import (
	"strconv"
	"strings"

	pb "omnifoni/reports/gen/reportspb"
)

func cdrCSVRow(c *pb.Cdr) []string {
	return []string{
		c.GetCallId(), c.GetAccountId(), c.GetDestination(), c.GetCli(),
		strconv.FormatInt(c.GetStartedAtMs(), 10), strconv.FormatInt(c.GetEndedAtMs(), 10),
		strconv.FormatInt(c.GetChargedSeconds(), 10), c.GetEndReason(), c.GetTrunkId(),
		c.GetRatePerSec(), strconv.FormatInt(c.GetAmountMinor(), 10),
		strconv.FormatBool(c.GetRateMissing()),
		c.GetAnswerState(), strconv.FormatInt(c.GetAnsweredAtMs(), 10),
		optionalInt64(c.PddMs), optionalInt64(c.AcdSeconds),
	}
}

// optionalInt64 renders an absent timing as an empty CSV field, never zero.
func optionalInt64(v *int64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatInt(*v, 10)
}

func summaryCSVRow(r *pb.SummaryRow) []string {
	return []string{r.GetKey(), strconv.FormatInt(r.GetCalls(), 10),
		strconv.FormatInt(r.GetSeconds(), 10), strconv.FormatInt(r.GetAmountMinor(), 10)}
}

func summaryTotalRow(r *pb.SummaryRow) []string {
	return []string{"TOTAL", strconv.FormatInt(r.GetCalls(), 10),
		strconv.FormatInt(r.GetSeconds(), 10), strconv.FormatInt(r.GetAmountMinor(), 10)}
}

func paymentCSVRow(p *pb.Payment) []string {
	return []string{
		strconv.FormatInt(p.GetPaymentId(), 10), p.GetEventId(), p.GetAccountId(),
		p.GetGateway(), strconv.FormatInt(p.GetAmountMinor(), 10), p.GetStatus(),
		strconv.FormatInt(p.GetCreatedAtMs(), 10),
	}
}

func chargeCSVRow(c *pb.Charge) []string {
	return []string{
		c.GetSessionId(), c.GetAccountId(),
		strconv.FormatInt(c.GetChargedSeconds(), 10), strconv.FormatInt(c.GetAmountMinor(), 10),
		strconv.FormatInt(c.GetBalanceAfter(), 10), strconv.FormatInt(c.GetLastChargedAtMs(), 10),
	}
}

func balanceCSVRow(b *pb.BalanceRow) []string {
	return []string{
		b.GetAccountId(), b.GetKind(), strconv.FormatInt(b.GetBalance(), 10),
		strconv.FormatInt(b.GetCreditLimit(), 10), b.GetCurrency(),
	}
}

// qualityCSVHeader is shared by the HTTP export and scheduled QoS artifacts.
var qualityCSVHeader = []string{
	"key", "attempts", "answered_calls", "unanswered_calls", "unknown_calls", "known_attempts",
	"asr", "acd_seconds", "pdd_avg_ms", "pdd_p95_ms",
	"status", "breaches", "insufficient",
	"target_asr", "target_acd_min_seconds", "target_pdd_p95_max_ms",
}

func qualityCSVRow(r QualityRow, eval SloEvaluation) []string {
	return qualityCSVRowWithKey(r.Key, r, eval)
}

// qualityTotalCSVRow is the TOTAL tail row; it is emitted only for non-empty
// results.
func qualityTotalCSVRow(r QualityRow, eval SloEvaluation) []string {
	return qualityCSVRowWithKey("TOTAL", r, eval)
}

func qualityCSVRowWithKey(key string, r QualityRow, eval SloEvaluation) []string {
	return []string{
		key,
		strconv.FormatInt(r.Attempts, 10), strconv.FormatInt(r.AnsweredCalls, 10),
		strconv.FormatInt(r.UnansweredCalls, 10), strconv.FormatInt(r.UnknownCalls, 10),
		strconv.FormatInt(r.KnownAttempts, 10),
		optionalFloat(r.ASR), optionalFloat(r.ACDSeconds), optionalFloat(r.PDDAvgMS),
		optionalInt64(r.PDDP95MS),
		eval.Status, strings.Join(eval.Breaches, "|"), strings.Join(eval.Insufficient, "|"),
		optionalFloat(eval.Targets.ASR), optionalInt64(eval.Targets.ACDMinSeconds),
		optionalInt64(eval.Targets.PDDP95MaxMS),
	}
}

// optionalFloat renders an absent metric as an empty CSV field, never zero.
func optionalFloat(v *float64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatFloat(*v, 'g', -1, 64)
}
