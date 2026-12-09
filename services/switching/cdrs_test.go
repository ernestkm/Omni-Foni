package main

import (
	"testing"
	"time"

	mediationpb "omnifoni/mediation/gen/mediationpb"
	pb "omnifoni/switching/gen/switchingpb"
)

func TestBuildCDR(t *testing.T) {
	start := time.UnixMilli(1000)
	c := &call{id: "c1", accountID: "a1", destination: "35551234567", cli: "35551234568", trunkID: "trunk-a", start: start}
	got := buildCDR(c, "balance_exhausted", 42, time.UnixMilli(43000))
	if got.GetCallId() != "c1" || got.GetAccountId() != "a1" ||
		got.GetDestination() != "35551234567" || got.GetCli() != "35551234568" ||
		got.GetStartedAtMs() != 1000 || got.GetEndedAtMs() != 43000 ||
		got.GetChargedSeconds() != 42 || got.GetEndReason() != "balance_exhausted" ||
		got.GetTrunkId() != "trunk-a" || got.GetAnswerState() != mediationpb.AnswerState_ANSWER_UNKNOWN ||
		got.GetAnsweredAtMs() != 0 {
		t.Fatalf("wrong CDR: %+v", got)
	}
}

func TestBuildCDRAnswerSnapshot(t *testing.T) {
	start := time.UnixMilli(1000)
	answeredAt := time.UnixMilli(2500)
	c := &call{
		id: "c1", accountID: "a1", destination: "35551234567", cli: "35551234568",
		trunkID: "trunk-a", start: start, answerState: pb.AnswerState_ANSWERED,
		answeredAt: answeredAt, stopping: true, terminalReason: "busy",
		terminalState: pb.AnswerState_ANSWERED,
	}
	got := buildCDR(c, "normal", 42, time.UnixMilli(43000))
	if got.GetEndReason() != "busy" || got.GetAnswerState() != mediationpb.AnswerState_ANSWERED ||
		got.GetAnsweredAtMs() != 2500 {
		t.Fatalf("wrong terminal answer snapshot: %+v", got)
	}
}
