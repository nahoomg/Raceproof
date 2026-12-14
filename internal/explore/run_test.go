package explore

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nahoomg/raceproof/internal/apptest"
	"github.com/nahoomg/raceproof/internal/config"
	"github.com/nahoomg/raceproof/internal/pgtemp"
)

// expected is SPEC §12.2: per endpoint, one "result status1 status2
// [waited]" per hold point, then the verdict and the noise columns.
var expected = map[string]struct {
	holds   []string
	verdict string
	noise   []string
}{
	"redeem-naive":        {[]string{"same 409 200", "race 200 200", "race 200 200 waited", "race 200 200 waited"}, "race", []string{"public.orders.created_at"}},
	"redeem-naive-simple": {[]string{"same 409 200", "race 200 200", "race 200 200 waited", "race 200 200 waited"}, "race", []string{"public.orders.created_at"}},
	"redeem-locked":       {[]string{"same 409 200", "same 200 409 waited", "same 200 409 waited", "same 200 409 waited"}, "no-race-found", []string{"public.orders.created_at"}},
	"redeem-atomic":       {[]string{"same 409 200", "same 200 409 waited", "same 200 409 waited"}, "no-race-found", []string{"public.orders.created_at"}},
	"redeem-autocommit":   {[]string{"race 200 200", "same 200 409"}, "race", []string{"public.orders.created_at"}},
	"signup-naive":        {[]string{"same 409 200", "race 200 200", "race 200 200"}, "race", []string{"public.users.created_at"}},
	"signup-unique":       {[]string{"same 409 200", "same 409 200", "same 200 409 waited"}, "no-race-found", nil},
}

func holdSummary(il *Interleave) string {
	s := fmt.Sprintf("%s %d %d", il.Result, il.Statuses[0], il.Statuses[1])
	if il.WaitedForLock {
		s += " waited"
	}
	if il.Reason != "" {
		s += " " + il.Reason
	}
	return s
}

// checkTestbed compares a run with §12.2, hold point by hold point.
func checkTestbed(t *testing.T, run *Run) {
	t.Helper()
	if len(run.Endpoints) != len(testbedEndpoints) {
		t.Fatalf("%d endpoints, want %d", len(run.Endpoints), len(testbedEndpoints))
	}
	for i, ep := range run.Endpoints {
		if ep.Name != testbedEndpoints[i].name {
			t.Errorf("endpoint %d is %s, want %s (config order)", i, ep.Name, testbedEndpoints[i].name)
		}
		want := expected[ep.Name]
		var got []string
		for k, il := range ep.Interleavings {
			got = append(got, holdSummary(il))
			if il.After != k+1 || il.Held != 1 {
				t.Errorf("%s: interleaving %d is %+v", ep.Name, k, il)
			}
			if il.Result == ResultRace && (il.Runs != 3 || il.DifferingRuns != 3) {
				t.Errorf("%s@%d: race in %d of %d runs, want 3 of 3", ep.Name, il.After, il.DifferingRuns, il.Runs)
			}
		}
		if !reflect.DeepEqual(got, want.holds) {
			t.Errorf("%s: holds\n got %q\nwant %q", ep.Name, got, want.holds)
		}
		if ep.Verdict != want.verdict {
			t.Errorf("%s: verdict %s (%s), want %s", ep.Name, ep.Verdict, ep.Reason, want.verdict)
		}
		if !reflect.DeepEqual(ep.NoiseColumns, want.noise) {
			t.Errorf("%s: noise %q, want %q", ep.Name, ep.NoiseColumns, want.noise)
		}
		if ep.SoloStatus != 200 || !reflect.DeepEqual(ep.SerialStatuses, [][2]int{{200, 409}}) {
			t.Errorf("%s: solo %d serial %v, want 200 and [200 409]", ep.Name, ep.SoloStatus, ep.SerialStatuses)
		}
	}
	wantCounts := map[string]int{VerdictRace: 4, VerdictNoRaceFound: 3, VerdictInconclusive: 0, VerdictSkipped: 0}
	if !reflect.DeepEqual(run.Counts, wantCounts) || run.Verdict != VerdictRace {
		t.Errorf("counts %v verdict %s, want %v race", run.Counts, run.Verdict, wantCounts)
	}
}

func TestAC5_5_TestbedResults(t *testing.T) {
	cfg, _ := testbedConfig(t)
	s := open(t, cfg, fastTiming())
	run, err := s.Check(context.Background(), cfg.Endpoints, Check{Confirm: 2})
	if err != nil {
		t.Fatal(err)
	}
	checkTestbed(t, run)
	// Timelines: the held request's first k statements come first, then
	// the hold marker.
	ep := run.Endpoints[0]
	il := ep.Interleavings[1] // redeem-naive@2
	if il.ID != "redeem-naive@2" {
		t.Fatalf("id %s", il.ID)
	}
	var seq []string
	for _, e := range il.Timeline {
		if e.Marker != "" {
			seq = append(seq, fmt.Sprintf("%s:%d", e.Marker, e.Request))
		} else {
			seq = append(seq, fmt.Sprintf("r%d.%d", e.Request, e.N))
		}
	}
	want := []string{"r1.1", "r1.2", "hold:1", "r2.1", "r2.2", "r2.3", "r2.4", "r2.5", "response:2", "release:1", "r1.3", "r1.4", "r1.5", "response:1"}
	if !reflect.DeepEqual(seq, want) {
		t.Errorf("timeline\n got %v\nwant %v", seq, want)
	}
	if len(il.Diff) == 0 {
		t.Error("race without a diff")
	}
}

// TestAC5_2_LockWaitIsNotAVerdict: at holds 3 and 4 of redeem-naive,
// request 2 waits for request 1's row lock and still loses an update.
func TestAC5_2_LockWaitIsNotAVerdict(t *testing.T) {
	cfg, _ := testbedConfig(t)
	s := open(t, cfg, fastTiming())
	ep, _ := cfg.Endpoint("redeem-naive")
	res, err := s.Endpoint(context.Background(), ep, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []int{3, 4} {
		il := res.Interleavings[k-1]
		if !il.WaitedForLock || il.Result != ResultRace {
			t.Errorf("hold %d: %s, want a race after a lock wait", k, holdSummary(il))
		}
		var sawWait bool
		for _, e := range il.Timeline {
			if e.Marker == MarkLockWait && e.Request == 2 {
				sawWait = true
			}
		}
		if !sawWait {
			t.Errorf("hold %d: no lock-wait marker in the timeline", k)
		}
	}
}

func TestAC5_1_HoldPointsInOrder(t *testing.T) {
	cfg, _ := testbedConfig(t)
	s := open(t, cfg, fastTiming())
	for _, name := range []string{"redeem-naive", "redeem-autocommit"} {
		ep, _ := cfg.Endpoint(name)
		res, err := s.Endpoint(context.Background(), ep, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Interleavings) != len(res.Statements)-1 {
			t.Fatalf("%s: %d interleavings for %d statements", name, len(res.Interleavings), len(res.Statements))
		}
		for i, il := range res.Interleavings {
			if il.After != i+1 || il.ID != InterleaveID(name, 1, i+1) {
				t.Errorf("%s: interleaving %d is %s after %d", name, i, il.ID, il.After)
			}
		}
	}
}

// TestAC5_1_PairRunsBothDirections uses a pair whose requests differ:
// request 1 redeems, request 2 signs up.
func TestAC5_1_PairRunsBothDirections(t *testing.T) {
	cfg, _ := testbedConfig(t)
	ep := config.Endpoint{Name: "pair", Method: "POST", Path: "/redeem/naive?code=GIFT50&amount=5000",
		With: &config.Request{Method: "POST", Path: "/signup/naive?email=sam@example.com"}}
	s := open(t, cfg, fastTiming())
	if _, err := s.Calibrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	res, err := s.Endpoint(context.Background(), ep, 0)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, il := range res.Interleavings {
		ids = append(ids, il.ID)
	}
	want := []string{"pair@1", "pair@2", "pair@3", "pair@4", "pair@1:r2", "pair@2:r2", "pair@3:r2"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("ids %v, want %v", ids, want)
	}
	if len(res.SerialStatuses) != 2 {
		t.Errorf("serial statuses %v, want both orders", res.SerialStatuses)
	}
	if res.Verdict != VerdictNoRaceFound {
		t.Errorf("verdict %s; the two requests touch different tables", res.Verdict)
	}
}

func flakyConfig(t *testing.T, mode, extra string) *config.Config {
	t.Helper()
	dsn := pgtemp.ForTest(t)
	loadSQL(t, dsn, itemsSchema)
	return appConfig(t, dsn, map[string]string{
		apptest.EnvApp:        mode,
		apptest.EnvDSN:        proxyDSN(dsn, ""),
		apptest.EnvFlakyExtra: extra,
	}, "[[endpoint]]\nname = \"flaky\"\npath = \"/flaky\"\n")
}

// TestAC5_3_FlakyWhenOnlySomeRunsDiffer: request 6 (hold 1, first run) writes an extra row and
// request 10 (the second confirmation) does too, but request 8 doesn't, so
// hold 1 differs in 2 runs of 3 and is flaky, never a race.
func TestAC5_3_FlakyWhenOnlySomeRunsDiffer(t *testing.T) {
	cfg := flakyConfig(t, "flaky", "6,10")
	s := open(t, cfg, fastTiming())
	run, err := s.Check(context.Background(), cfg.Endpoints, Check{Confirm: 2})
	if err != nil {
		t.Fatal(err)
	}
	ep := run.Endpoints[0]
	if len(ep.Interleavings) == 0 {
		t.Fatalf("no interleavings: %+v", ep)
	}
	il := ep.Interleavings[0]
	if il.Result != ResultFlaky || il.Runs != 3 || il.DifferingRuns != 2 {
		t.Fatalf("hold 1: %s, %d of %d runs differ; want flaky, 2 of 3", il.Result, il.DifferingRuns, il.Runs)
	}
	if ep.Verdict != VerdictInconclusive || run.Verdict != VerdictInconclusive {
		t.Errorf("verdict %s / %s, want inconclusive", ep.Verdict, run.Verdict)
	}
}

// TestAC5_3_DivergedWhenTraceChanges: from request 6 on, the app runs a different count
// query, so the statement at hold 2 doesn't match the trace.
func TestAC5_3_DivergedWhenTraceChanges(t *testing.T) {
	cfg := flakyConfig(t, "diverge", "")
	s := open(t, cfg, fastTiming())
	run, err := s.Check(context.Background(), cfg.Endpoints, Check{Confirm: 2})
	if err != nil {
		t.Fatal(err)
	}
	ep := run.Endpoints[0]
	var got []string
	for _, il := range ep.Interleavings {
		got = append(got, il.Result+" "+il.Reason)
	}
	if len(got) < 2 || got[1] != "inconclusive diverged" {
		t.Fatalf("results %q, want hold 2 inconclusive diverged", got)
	}
	if ep.Verdict != VerdictInconclusive {
		t.Errorf("verdict %s, want inconclusive", ep.Verdict)
	}
}

func TestAC5_4_VerdictRules(t *testing.T) {
	ils := func(results ...string) []*Interleave {
		var out []*Interleave
		for _, r := range results {
			out = append(out, &Interleave{Result: r})
		}
		return out
	}
	cases := []struct {
		results []string
		want    string
	}{
		{nil, VerdictNoRaceFound},
		{[]string{ResultSame, ResultSame}, VerdictNoRaceFound},
		{[]string{ResultSame, ResultFlaky}, VerdictInconclusive},
		{[]string{ResultInconclusive, ResultSame}, VerdictInconclusive},
		{[]string{ResultFlaky, ResultRace, ResultInconclusive}, VerdictRace},
	}
	for _, c := range cases {
		if got := EndpointVerdict(ils(c.results...)); got != c.want {
			t.Errorf("%v: %s, want %s", c.results, got, c.want)
		}
	}
	eps := []*Endpoint{{Verdict: VerdictSkipped, Reason: ReasonSoloFailed}, {Verdict: VerdictNoRaceFound}}
	if v := OverallVerdict(eps); v != VerdictNoRaceFound {
		t.Errorf("overall %s", v)
	}
	eps = append(eps, &Endpoint{Verdict: VerdictInconclusive})
	if v := OverallVerdict(eps); v != VerdictInconclusive {
		t.Errorf("overall %s", v)
	}
	eps = append(eps, &Endpoint{Verdict: VerdictRace})
	if v := OverallVerdict(eps); v != VerdictRace {
		t.Errorf("overall %s", v)
	}
}

// TestAC5_6_TwoRunsSameJSON compares two runs apart from timings and
// noise values.
func TestAC5_6_TwoRunsSameJSON(t *testing.T) {
	cfg, _ := testbedConfig(t)
	s := open(t, cfg, fastTiming())
	var shapes []string
	for range 2 {
		run, err := s.Check(context.Background(), cfg.Endpoints, Check{Confirm: 2})
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for _, ep := range run.Endpoints {
			fmt.Fprintf(&b, "%s %s %s %v %v\n", ep.Name, ep.Verdict, ep.Reason, ep.NoiseColumns, ep.Statements)
			for _, il := range ep.Interleavings {
				fmt.Fprintf(&b, "  %s %s %d/%d %+v\n", il.ID, holdSummary(il), il.DifferingRuns, il.Runs, il.Diff)
			}
		}
		shapes = append(shapes, b.String())
	}
	if shapes[0] != shapes[1] {
		t.Errorf("runs differ:\n%s\n---\n%s", shapes[0], shapes[1])
	}
}

// TestAC5_7_BudgetSkipsRemaining: once the budget has passed, the remaining endpoints are
// skipped, in config order.
func TestAC5_7_BudgetSkipsRemaining(t *testing.T) {
	cfg, _ := testbedConfig(t)
	s := open(t, cfg, fastTiming())
	clock := time.Unix(0, 0)
	calls := 0
	c := Check{Confirm: 0, Budget: 10 * time.Second, now: func() time.Time {
		calls++
		// start, then endpoint 1 at +0s, endpoint 2 at +20s.
		if calls >= 3 {
			return clock.Add(20 * time.Second)
		}
		return clock
	}}
	run, err := s.Check(context.Background(), cfg.Endpoints[:3], c)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ep := range run.Endpoints {
		got = append(got, ep.Name+" "+ep.Verdict+" "+ep.Reason)
	}
	want := []string{"redeem-naive race ", "redeem-naive-simple skipped budget", "redeem-locked skipped budget"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if run.Counts[VerdictSkipped] != 2 || run.Verdict != VerdictRace {
		t.Errorf("counts %v verdict %s", run.Counts, run.Verdict)
	}
}
