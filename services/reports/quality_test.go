package main

import (
	"context"
	"math"
	"testing"
	"time"
)

// qualityCdr builds a CDR whose answer timing is expressed relative to start;
// answerAfter is ignored for non-answered states.
func qualityCdr(id, acct, dest, trunk, state string, start time.Time, answerAfter, endAfter time.Duration) CdrRow {
	r := testRow(id, acct, dest, trunk, "normal", start, int64(endAfter/time.Second), 0)
	r.EndedAt = start.Add(endAfter)
	r.AnswerState = state
	if state == answerAnswered {
		r.AnsweredAt = start.Add(answerAfter)
	}
	return r
}

func wantFloat(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %v", name, want)
	}
	if math.Abs(*got-want) > 1e-9 {
		t.Fatalf("%s = %v, want %v", name, *got, want)
	}
}

func wantInt(t *testing.T, name string, got *int64, want int64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %d", name, want)
	}
	if *got != want {
		t.Fatalf("%s = %d, want %d", name, *got, want)
	}
}

func wantNilMetrics(t *testing.T, name string, r QualityRow) {
	t.Helper()
	if r.ASR != nil || r.ACDSeconds != nil || r.PDDAvgMS != nil || r.PDDP95MS != nil {
		t.Fatalf("%s metrics = %+v, want all nil", name, r)
	}
}

func TestCallQualityMixedOutcomes(t *testing.T) {
	reset(t)
	day := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	seed(t,
		qualityCdr("q1", "a1", "27820001", "trunk-1", answerAnswered, day, 2*time.Second, 62*time.Second),
		qualityCdr("q2", "a1", "27820002", "trunk-1", answerAnswered, day.Add(time.Minute), 1*time.Second, 31*time.Second),
		qualityCdr("q3", "a1", "27820003", "trunk-1", answerUnanswered, day.Add(2*time.Minute), 0, 20*time.Second),
		qualityCdr("q4", "a2", "27820004", "trunk-2", answerUnknown, day.Add(3*time.Minute), 0, 60*time.Second),
		qualityCdr("q5", "a2", "3555999", "trunk-2", answerAnswered, day.Add(4*time.Minute), 200*time.Millisecond, 900*time.Millisecond),
		qualityCdr("q6", "a2", "27820005", "trunk-2", answerUnanswered, day.Add(5*time.Minute), 0, 10*time.Second),
	)
	f := Filter{From: day, To: day.Add(24 * time.Hour)}

	rows, totals, err := store.CallQuality(context.Background(), f, GroupAccount, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want 2", rows)
	}
	a1, a2 := rows[0], rows[1]
	if a1.Key != "a1" || a2.Key != "a2" { // attempts tie 3/3 -> key ASC
		t.Fatalf("keys = %q,%q, want a1,a2", a1.Key, a2.Key)
	}
	if a1.Attempts != 3 || a1.AnsweredCalls != 2 || a1.UnansweredCalls != 1 ||
		a1.UnknownCalls != 0 || a1.KnownAttempts != 3 {
		t.Fatalf("a1 counts = %+v", a1)
	}
	wantFloat(t, "a1 asr", a1.ASR, 2.0/3.0)
	wantFloat(t, "a1 acd", a1.ACDSeconds, 45)
	wantFloat(t, "a1 pdd avg", a1.PDDAvgMS, 1500)
	wantInt(t, "a1 pdd p95", a1.PDDP95MS, 2000)

	if a2.Attempts != 3 || a2.AnsweredCalls != 1 || a2.UnansweredCalls != 1 ||
		a2.UnknownCalls != 1 || a2.KnownAttempts != 2 {
		t.Fatalf("a2 counts = %+v", a2)
	}
	wantFloat(t, "a2 asr", a2.ASR, 0.5)
	wantFloat(t, "a2 acd", a2.ACDSeconds, 0.7) // sub-second ACD stays floating
	wantFloat(t, "a2 pdd avg", a2.PDDAvgMS, 200)
	wantInt(t, "a2 pdd p95", a2.PDDP95MS, 200)

	if totals.Attempts != 6 || totals.AnsweredCalls != 3 || totals.UnansweredCalls != 2 ||
		totals.UnknownCalls != 1 || totals.KnownAttempts != 5 {
		t.Fatalf("totals counts = %+v", totals)
	}
	wantFloat(t, "totals asr", totals.ASR, 0.6) // 3/5, not (2/3+1/2)/2
	wantFloat(t, "totals acd", totals.ACDSeconds, 90.7/3)
	wantFloat(t, "totals pdd avg", totals.PDDAvgMS, 3200.0/3.0)
	wantInt(t, "totals pdd p95", totals.PDDP95MS, 2000)
}

func TestCallQualityEveryGroup(t *testing.T) {
	reset(t)
	day := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	seed(t,
		qualityCdr("g1", "a1", "27820001", "trunk-1", answerAnswered, day, time.Second, time.Minute),
		qualityCdr("g2", "a1", "27820002", "trunk-1", answerUnanswered, day.Add(time.Minute), 0, time.Minute),
		qualityCdr("g3", "a2", "3555999", "trunk-2", answerUnknown, day.Add(24*time.Hour), 0, time.Minute),
	)
	ctx := context.Background()
	f := Filter{From: day, To: day.Add(48 * time.Hour)}

	cases := []struct {
		group  GroupBy
		prefix int
		want   []string
	}{
		{GroupDay, 0, []string{"2026-11-10", "2026-11-11"}},
		{GroupAccount, 0, []string{"a1", "a2"}},
		{GroupTrunk, 0, []string{"trunk-1", "trunk-2"}},
		{GroupDestination, 0, []string{"27820001", "27820002", "3555999"}},
		{GroupPrefix, 3, []string{"278", "355"}},
		{GroupPrefix, 2, []string{"27", "35"}},
	}
	for _, c := range cases {
		rows, _, err := store.CallQuality(ctx, f, c.group, c.prefix)
		if err != nil {
			t.Fatalf("%s/%d: %v", c.group, c.prefix, err)
		}
		if len(rows) != len(c.want) {
			t.Fatalf("%s/%d keys = %v, want %v", c.group, c.prefix, qualityKeys(rows), c.want)
		}
		for i, r := range rows {
			if r.Key != c.want[i] {
				t.Fatalf("%s/%d keys = %v, want %v", c.group, c.prefix, qualityKeys(rows), c.want)
			}
		}
	}
	if _, _, err := store.CallQuality(ctx, f, GroupBy("bogus"), 0); err == nil {
		t.Fatal("unknown group = nil error, want error")
	}
}

func qualityKeys(rows []QualityRow) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Key
	}
	return out
}

// An unanswered-only group has a known denominator and no answered calls: ASR
// is present as 0 (it is not absent), while ACD/PDD stay null.
func TestCallQualityUnansweredOnlyASRIsZero(t *testing.T) {
	reset(t)
	day := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	seed(t,
		qualityCdr("ua1", "a1", "27820001", "trunk-1", answerUnanswered, day, 0, 20*time.Second),
		qualityCdr("ua2", "a1", "27820002", "trunk-1", answerUnanswered, day.Add(time.Minute), 0, 30*time.Second),
	)
	rows, totals, err := store.CallQuality(context.Background(),
		Filter{From: day, To: day.Add(24 * time.Hour)}, GroupAccount, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want 1", rows)
	}
	if rows[0].ASR == nil || *rows[0].ASR != 0 {
		t.Fatalf("asr = %v, want present 0", rows[0].ASR)
	}
	if rows[0].ACDSeconds != nil || rows[0].PDDAvgMS != nil || rows[0].PDDP95MS != nil {
		t.Fatalf("timings = %+v, want nil", rows[0])
	}
	if totals.ASR == nil || *totals.ASR != 0 {
		t.Fatalf("totals asr = %v, want present 0", totals.ASR)
	}
}

func TestCallQualityEmptySetIsNil(t *testing.T) {
	reset(t)
	day := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	rows, totals, err := store.CallQuality(context.Background(),
		Filter{From: day, To: day.Add(24 * time.Hour)}, GroupAccount, 0)
	if err != nil {
		t.Fatal(err)
	}
	if rows != nil {
		t.Fatalf("rows = %+v, want nil", rows)
	}
	if totals.Attempts != 0 || totals.KnownAttempts != 0 {
		t.Fatalf("totals = %+v, want zero counts", totals)
	}
	wantNilMetrics(t, "empty totals", totals)
}

func TestCallQualityTotalsAreIndependentOfGroups(t *testing.T) {
	reset(t)
	day := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	// a1 pdd [1000,2000] acd [10,20]; a2 pdd [3000,4000] acd [30,40].
	answered := func(id, acct string, at time.Time, pdd, acd time.Duration) CdrRow {
		r := qualityCdr(id, acct, "27820001", "trunk-1", answerAnswered, at, pdd, pdd+acd)
		return r
	}
	seed(t,
		answered("t1", "a1", day, 1*time.Second, 10*time.Second),
		answered("t2", "a1", day.Add(time.Minute), 2*time.Second, 20*time.Second),
		answered("t3", "a2", day.Add(2*time.Minute), 3*time.Second, 30*time.Second),
		answered("t4", "a2", day.Add(3*time.Minute), 4*time.Second, 40*time.Second),
	)
	rows, totals, err := store.CallQuality(context.Background(),
		Filter{From: day, To: day.Add(24 * time.Hour)}, GroupAccount, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	// per-group p95 is 2000 and 4000; their sum (6000) must not be the total.
	wantInt(t, "a1 p95", rows[0].PDDP95MS, 2000)
	wantInt(t, "a2 p95", rows[1].PDDP95MS, 4000)
	wantInt(t, "totals p95", totals.PDDP95MS, 4000)
	// group ACD means are 15 and 35; the whole-set mean is 25, not their sum.
	wantFloat(t, "a1 acd", rows[0].ACDSeconds, 15)
	wantFloat(t, "a2 acd", rows[1].ACDSeconds, 35)
	wantFloat(t, "totals acd", totals.ACDSeconds, 25)
	wantFloat(t, "a1 pdd avg", rows[0].PDDAvgMS, 1500)
	wantFloat(t, "a2 pdd avg", rows[1].PDDAvgMS, 3500)
	wantFloat(t, "totals pdd avg", totals.PDDAvgMS, 2500)
	wantFloat(t, "totals asr", totals.ASR, 1)
}

func TestCallQualityExactP95(t *testing.T) {
	reset(t)
	day := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	var rows []CdrRow
	for i := 1; i <= 21; i++ {
		pdd := time.Duration(i) * time.Second
		r := qualityCdr("p"+string(rune('a'+i)), "a1", "27820001", "trunk-1", answerAnswered,
			day.Add(time.Duration(i)*time.Minute), pdd, pdd+30*time.Second)
		rows = append(rows, r)
	}
	seed(t, rows...)

	got, totals, err := store.CallQuality(context.Background(),
		Filter{From: day, To: day.Add(24 * time.Hour)}, GroupAccount, 0)
	if err != nil {
		t.Fatal(err)
	}
	// pdd 1000..21000 ms, exact index floor(0.95*21)=19 -> 20000 ms. An
	// approximate quantile would not land exactly on a seeded value.
	wantInt(t, "exact p95", got[0].PDDP95MS, 20000)
	wantInt(t, "exact totals p95", totals.PDDP95MS, 20000)
}
