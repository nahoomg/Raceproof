package explore

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nahoomg/raceproof/internal/app"
	"github.com/nahoomg/raceproof/internal/config"
	"github.com/nahoomg/raceproof/internal/dbstate"
	"github.com/nahoomg/raceproof/internal/hints"
	"github.com/nahoomg/raceproof/internal/wire"
)

// Interleaving results and endpoint verdicts (SPEC §6.7).
const (
	ResultSame         = "same"
	ResultRace         = "race"
	ResultFlaky        = "flaky"
	ResultInconclusive = "inconclusive"

	VerdictRace         = "race"
	VerdictNoRaceFound  = "no-race-found"
	VerdictInconclusive = "inconclusive"
	VerdictSkipped      = "skipped"
)

// Run is the outcome of a whole check.
type Run struct {
	ServerVersion string
	Seconds       float64
	Verdict       string
	Counts        map[string]int
	Endpoints     []*Endpoint
}

// Endpoint is one endpoint's outcome.
type Endpoint struct {
	Name           string
	Verdict        string
	Reason         string
	Requests       []config.Request // request 1, then request 2 for a with pair
	SoloStatus     int
	SerialStatuses [][2]int      // one pair per serial order
	NoiseColumns   []string      // schema.table.column
	Statements     []Statement   // request 1's trace
	Statements2    []Statement   // request 2's trace, for a with pair
	Interleavings  []*Interleave // by direction, then hold point
	// Hints are the first race's hints (§6.8).
	Hints []string

	noise  []dbstate.Column
	serial []dbstate.Canon
}

// Interleave is one hold point's outcome.
type Interleave struct {
	ID            string
	Held          int // which request was held: 1, or 2 for a pair's reverse direction
	After         int // the hold point k
	SQL           string
	WaitedForLock bool
	Pipelined     bool
	Statuses      [2]int // request 1, then request 2
	Result        string
	Reason        string
	Runs          int
	DifferingRuns int
	Diff          []dbstate.TableDiff
	Hints         []string
	Timeline      []TimelineEntry
	// HeldTrace is the held request's trace, for hints.
	HeldTrace []Statement
}

// Timeline marker kinds.
const (
	MarkHold     = "hold"
	MarkLockWait = "lock-wait"
	MarkRelease  = "release"
	MarkResponse = "response"
)

// TimelineEntry is one statement, or a marker, in the order the proxy saw it.
type TimelineEntry struct {
	Request int    // 1 or 2
	N       int    // the statement's position in its request's sequence, from 1
	SQL     string // normalized
	Raw     string // as the app sent it
	Tag     string
	Ms      float64 // since the hold was set
	Marker  string  // set for markers; SQL and Tag are empty then
	Status  int     // for response markers
}

// Check settings.
type Check struct {
	Confirm int           // extra runs to confirm a difference
	Budget  time.Duration // endpoints that would start after this are skipped
	now     func() time.Time
}

// Checker runs check over a session.
func (s *Session) Check(ctx context.Context, eps []config.Endpoint, c Check) (*Run, error) {
	now := c.now
	if now == nil {
		now = time.Now
	}
	start := now()
	run := &Run{ServerVersion: s.Admin.ServerVersion(), Counts: map[string]int{
		VerdictRace: 0, VerdictNoRaceFound: 0, VerdictInconclusive: 0, VerdictSkipped: 0,
	}}
	if _, err := s.Calibrate(ctx); err != nil {
		return nil, err
	}
	for _, ep := range eps {
		var res *Endpoint
		if c.Budget > 0 && now().Sub(start) >= c.Budget {
			r1, r2 := ep.Requests()
			res = &Endpoint{Name: ep.Name, Verdict: VerdictSkipped, Reason: ReasonBudget, Requests: requestList(ep, r1, r2)}
		} else {
			var err error
			res, err = s.Endpoint(ctx, ep, c.Confirm)
			if err != nil {
				return nil, err
			}
		}
		run.Endpoints = append(run.Endpoints, res)
		run.Counts[res.Verdict]++
	}
	run.Verdict = OverallVerdict(run.Endpoints)
	run.Seconds = time.Since(start).Seconds()
	return run, nil
}

// OverallVerdict is race if any endpoint has a race, else inconclusive if
// any is inconclusive, else no-race-found.
func OverallVerdict(eps []*Endpoint) string {
	v := VerdictNoRaceFound
	for _, e := range eps {
		switch e.Verdict {
		case VerdictRace:
			return VerdictRace
		case VerdictInconclusive:
			v = VerdictInconclusive
		}
	}
	return v
}

func requestList(ep config.Endpoint, r1, r2 config.Request) []config.Request {
	if ep.With != nil {
		return []config.Request{r1, r2}
	}
	return []config.Request{r1}
}

// Endpoint runs one endpoint: solo traces, serial runs, interleavings and
// the verdict.
func (s *Session) Endpoint(ctx context.Context, ep config.Endpoint, confirm int) (*Endpoint, error) {
	res, tr1, tr2, err := s.prepare(ctx, ep)
	if err != nil || res.Verdict == VerdictSkipped {
		return res, err
	}
	type direction struct {
		held  int
		trace []Statement
	}
	dirs := []direction{{1, tr1}}
	if ep.With != nil {
		dirs = append(dirs, direction{2, tr2})
	}
	for _, d := range dirs {
		for k := 1; k < len(d.trace); k++ {
			il, err := s.interleaveConfirmed(ctx, ep, res, d.held, k, d.trace, confirm)
			if err != nil {
				return nil, err
			}
			res.Interleavings = append(res.Interleavings, il)
		}
	}
	res.Verdict = EndpointVerdict(res.Interleavings)
	for _, il := range res.Interleavings {
		if il.Result != ResultRace {
			continue
		}
		il.Hints = hints.For(hintStatements(il.HeldTrace), il.After)
		if res.Hints == nil {
			res.Hints = il.Hints
		}
	}
	return res, nil
}

// prepare runs the solo traces and the serial runs. The endpoint comes back
// with the skipped verdict when either gives a reason.
func (s *Session) prepare(ctx context.Context, ep config.Endpoint) (*Endpoint, []Statement, []Statement, error) {
	r1, r2 := ep.Requests()
	res := &Endpoint{Name: ep.Name, Requests: requestList(ep, r1, r2)}
	s.Log.Info("endpoint", "name", ep.Name)

	tr1, reason, err := s.Solo(ctx, r1)
	if err != nil {
		return nil, nil, nil, err
	}
	res.SoloStatus = tr1.Response.Status
	res.Statements = tr1.Statements
	if reason != "" {
		res.Verdict, res.Reason = VerdictSkipped, reason
		return res, nil, nil, nil
	}
	tr2 := tr1
	if ep.With != nil {
		tr2, reason, err = s.Solo(ctx, r2)
		if err != nil {
			return nil, nil, nil, err
		}
		res.Statements2 = tr2.Statements
		if reason != "" {
			res.Verdict, res.Reason = VerdictSkipped, reason
			return res, nil, nil, nil
		}
	}
	reason, err = s.Serial(ctx, ep, res)
	if err != nil {
		return nil, nil, nil, err
	}
	if reason != "" {
		res.Verdict, res.Reason = VerdictSkipped, reason
		return res, nil, nil, nil
	}
	return res, tr1.Statements, tr2.Statements, nil
}

// Replay runs one interleaving once, after the solo traces and serial runs
// it needs (§6.9). The interleaving's result is race when the final state
// differs from every serial state, and same otherwise. When the endpoint is
// skipped, or the request doesn't have k statements any more, the
// interleaving is nil and the endpoint says why.
func (s *Session) Replay(ctx context.Context, ep config.Endpoint, held, k int) (*Endpoint, *Interleave, error) {
	if _, err := s.Calibrate(ctx); err != nil {
		return nil, nil, err
	}
	res, tr1, tr2, err := s.prepare(ctx, ep)
	if err != nil || res.Verdict == VerdictSkipped {
		return res, nil, err
	}
	trace := tr1
	if held == 2 {
		if ep.With == nil {
			return nil, nil, fmt.Errorf("%s has no with request to hold", ep.Name)
		}
		trace = tr2
	}
	if k < 1 || k >= len(trace) {
		res.Verdict, res.Reason = VerdictInconclusive, ReasonDiverged
		return res, nil, nil
	}
	il, differs, err := s.Interleave(ctx, ep, res, held, k, trace)
	if err != nil {
		return nil, nil, err
	}
	il.Runs = 1
	if il.Result == "" {
		il.Result = ResultSame
		if differs {
			il.Result, il.DifferingRuns = ResultRace, 1
		}
	}
	if il.Result == ResultRace {
		il.Hints = hints.For(hintStatements(trace), k)
	}
	res.Interleavings = []*Interleave{il}
	res.Verdict = EndpointVerdict(res.Interleavings)
	return res, il, nil
}

// ParseID splits an interleaving ID: name@k, or name@k:r2.
func ParseID(id string) (name string, held, k int, ok bool) {
	at := strings.LastIndex(id, "@")
	if at <= 0 {
		return "", 0, 0, false
	}
	name, rest := id[:at], id[at+1:]
	held = 1
	if r, found := strings.CutSuffix(rest, ":r2"); found {
		held, rest = 2, r
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 1 {
		return "", 0, 0, false
	}
	return name, held, n, true
}

func hintStatements(trace []Statement) []hints.Statement {
	out := make([]hints.Statement, len(trace))
	for i, st := range trace {
		out[i] = hints.Statement{SQL: st.Fingerprint, InTx: st.InTx}
	}
	return out
}

// EndpointVerdict applies AC5.4.
func EndpointVerdict(ils []*Interleave) string {
	v := VerdictNoRaceFound
	for _, il := range ils {
		switch il.Result {
		case ResultRace:
			return VerdictRace
		case ResultFlaky, ResultInconclusive:
			v = VerdictInconclusive
		}
	}
	return v
}

// Serial runs each one-at-a-time order twice, finds the noise columns and
// keeps the serial states (§6.5). It returns unstable-baseline when two runs
// of the same order still differ once noise is masked.
func (s *Session) Serial(ctx context.Context, ep config.Endpoint, res *Endpoint) (string, error) {
	r1, r2 := ep.Requests()
	orders := [][2]config.Request{{r1, r2}}
	if ep.With != nil {
		orders = append(orders, [2]config.Request{r2, r1})
	}
	type pair struct {
		a, b     dbstate.State
		statuses [2]int
	}
	var runs []pair
	noise := map[string]dbstate.Column{}
	for oi, o := range orders {
		var p pair
		for i := range 2 {
			st, statuses, err := s.serialOnce(ctx, o)
			if err != nil {
				return "", err
			}
			if i == 0 {
				p.a = st
			} else {
				p.b = st
				p.statuses = statuses
			}
		}
		// Statuses are always request 1, then request 2.
		if oi == 1 {
			p.statuses[0], p.statuses[1] = p.statuses[1], p.statuses[0]
		}
		for _, c := range s.Admin.NoiseColumns(p.a, p.b) {
			noise[c.String()] = c
		}
		runs = append(runs, p)
		res.SerialStatuses = append(res.SerialStatuses, p.statuses)
	}
	for _, k := range sortedColumnKeys(noise) {
		res.noise = append(res.noise, noise[k])
		res.NoiseColumns = append(res.NoiseColumns, k)
	}
	for _, p := range runs {
		ca, cb := s.Admin.Canonical(p.a, res.noise), s.Admin.Canonical(p.b, res.noise)
		if !ca.Equal(cb) {
			return ReasonUnstableBaseline, nil
		}
		res.serial = append(res.serial, cb)
	}
	return "", nil
}

func sortedColumnKeys(m map[string]dbstate.Column) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// serialOnce resets, sends the two requests one after the other and reads
// the raw state.
func (s *Session) serialOnce(ctx context.Context, o [2]config.Request) (dbstate.State, [2]int, error) {
	var statuses [2]int
	if err := s.Reset(ctx); err != nil {
		return nil, statuses, err
	}
	for i, r := range o {
		resp := s.Client.Send(ctx, AppRequest(r))
		if err := ctx.Err(); err != nil {
			return nil, statuses, err
		}
		statuses[i] = resp.Status
		s.waitQuiet(ctx)
	}
	st, err := s.Admin.Raw(ctx)
	if err != nil {
		return nil, statuses, &EnvError{Err: err}
	}
	return st, statuses, nil
}

// interleaveConfirmed runs one interleaving and, if it differs, confirm more
// times (AC5.3).
func (s *Session) interleaveConfirmed(ctx context.Context, ep config.Endpoint, res *Endpoint, held, k int, trace []Statement, confirm int) (*Interleave, error) {
	first, differs, err := s.Interleave(ctx, ep, res, held, k, trace)
	if err != nil {
		return nil, err
	}
	first.Runs = 1
	if first.Result == ResultInconclusive {
		return first, nil
	}
	if !differs {
		first.Result = ResultSame
		return first, nil
	}
	first.DifferingRuns = 1
	for range confirm {
		_, again, err := s.Interleave(ctx, ep, res, held, k, trace)
		if err != nil {
			return nil, err
		}
		first.Runs++
		if again {
			first.DifferingRuns++
		}
	}
	if first.DifferingRuns == first.Runs {
		first.Result = ResultRace
	} else {
		first.Result = ResultFlaky
	}
	s.Log.Info("interleaving", "id", first.ID, "result", first.Result, "runs", first.Runs, "differing", first.DifferingRuns)
	return first, nil
}

// InterleaveID names an interleaving: name@k, or name@k:r2 when request 2
// was held.
func InterleaveID(name string, held, k int) string {
	if held == 2 {
		return fmt.Sprintf("%s@%d:r2", name, k)
	}
	return fmt.Sprintf("%s@%d", name, k)
}

type sent struct {
	resp app.Response
}

func (s *Session) send(ctx context.Context, r config.Request) <-chan sent {
	ch := make(chan sent, 1)
	go func() { ch <- sent{s.Client.Send(ctx, AppRequest(r))} }()
	return ch
}

// Interleave runs one interleaving (§6.6): the held request stops after
// statement k, the inside request runs to completion (or until it waits for
// the held request's lock), and the held request is released. differs
// reports whether the final canonical state matches no serial state; it's
// meaningful only when the result isn't inconclusive.
func (s *Session) Interleave(ctx context.Context, ep config.Endpoint, res *Endpoint, held, k int, trace []Statement) (*Interleave, bool, error) {
	r1, r2 := ep.Requests()
	heldReq, insideReq := r1, r2
	if held == 2 {
		heldReq, insideReq = r2, r1
	}
	il := &Interleave{ID: InterleaveID(ep.Name, held, k), Held: held, After: k, SQL: trace[k-1].Fingerprint, HeldTrace: trace}
	if err := s.Reset(ctx); err != nil {
		return nil, false, err
	}
	timeout := s.Config.App.RequestTimeout.Duration
	mark := s.Proxy.Mark()
	heldCh := s.Proxy.Hold(k)
	defer s.Proxy.Release()
	start := time.Now()
	heldResp := s.send(ctx, heldReq)

	var markers []TimelineEntry
	marker := func(kind string, req, status int) {
		markers = append(markers, TimelineEntry{Request: req, Marker: kind, Status: status, Ms: float64(time.Since(start).Microseconds()) / 1000})
	}
	inside := 3 - held
	var heldResult, insideResult *app.Response
	finish := func() {
		// Never leave a request running into the next experiment.
		s.Proxy.Release()
		if heldResult == nil {
			r := (<-heldResp).resp
			heldResult = &r
		}
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-heldCh:
	case r := <-heldResp:
		heldResult = &r.resp
		s.Proxy.Release()
		if r.resp.Timeout {
			il.Result, il.Reason = ResultInconclusive, ReasonHoldNotReached
		} else {
			il.Result, il.Reason = ResultInconclusive, ReasonDiverged
		}
		il.Statuses[held-1] = r.resp.Status
		return il, false, nil
	case <-timer.C:
		il.Result, il.Reason = ResultInconclusive, ReasonHoldNotReached
		finish()
		return il, false, nil
	case <-ctx.Done():
		finish()
		return nil, false, ctx.Err()
	}
	info, _ := s.Proxy.Held()
	il.Pipelined = info.Pipelined
	marker(MarkHold, held, 0)
	if info.Event.Fingerprint != trace[k-1].Fingerprint {
		il.Result, il.Reason = ResultInconclusive, ReasonDiverged
		finish()
		il.Statuses[held-1] = heldResult.Status
		return il, false, nil
	}

	insideResp := s.send(ctx, insideReq)
	insideDeadline := time.NewTimer(timeout)
	defer insideDeadline.Stop()
	poll := time.NewTicker(s.Timing.LockPoll)
	defer poll.Stop()
	var blockedSince time.Time
watch:
	for {
		select {
		case r := <-insideResp:
			insideResult = &r.resp
			marker(MarkResponse, inside, r.resp.Status)
			break watch
		case <-insideDeadline.C:
			break watch
		case <-ctx.Done():
			finish()
			<-insideResp
			return nil, false, ctx.Err()
		case <-poll.C:
			pids, err := s.Admin.BlockedBy(ctx, info.PID)
			if err != nil {
				finish()
				<-insideResp
				return nil, false, &EnvError{Err: err}
			}
			if len(pids) == 0 {
				blockedSince = time.Time{}
				continue
			}
			if blockedSince.IsZero() {
				blockedSince = time.Now()
			}
			if time.Since(blockedSince) >= s.Timing.LockThreshold {
				// A lock wait only means request 1 must go on so request 2
				// can finish. It never decides the result.
				il.WaitedForLock = true
				marker(MarkLockWait, inside, 0)
				break watch
			}
		}
	}
	s.Proxy.Release()
	marker(MarkRelease, held, 0)

	wait := func(ch <-chan sent) app.Response {
		select {
		case r := <-ch:
			return r.resp
		case <-time.After(timeout + time.Second):
			return app.Response{Timeout: true}
		}
	}
	if insideResult == nil {
		r := wait(insideResp)
		insideResult = &r
		marker(MarkResponse, inside, r.Status)
	}
	h := wait(heldResp)
	heldResult = &h
	marker(MarkResponse, held, h.Status)
	il.Statuses[held-1] = heldResult.Status
	il.Statuses[inside-1] = insideResult.Status
	if heldResult.Timeout || insideResult.Timeout {
		il.Result, il.Reason = ResultInconclusive, ReasonRequestTimeout
		return il, false, nil
	}
	s.waitQuiet(ctx)
	events := s.Proxy.Events(mark)
	il.Timeline = s.timeline(events, markers, info, held, inside, insideResult.At, start)

	raw, err := s.Admin.Raw(ctx)
	if err != nil {
		return nil, false, &EnvError{Err: err}
	}
	canon := s.Admin.Canonical(raw, res.noise)
	diff := dbstate.Diff(canon, res.serial...)
	il.Diff = diff
	return il, diff != nil, nil
}

// timeline attributes each event to a request (§6.3) and merges in the
// markers, in time order.
func (s *Session) timeline(events []wire.Event, markers []TimelineEntry, info wire.HeldInfo, held, inside int, insideDone time.Time, start time.Time) []TimelineEntry {
	insideConns := map[int]bool{}
	released := false
	var releaseAt time.Time
	for _, m := range markers {
		if m.Marker == MarkRelease {
			released = true
			releaseAt = start.Add(time.Duration(m.Ms * float64(time.Millisecond)))
		}
	}
	n := map[int]int{}
	var out []TimelineEntry
	for _, e := range events {
		if s.noise[e.Fingerprint] {
			continue
		}
		req := held
		switch {
		case e.Seq <= info.Event.Seq:
			req = held
		case !released || e.At.Before(releaseAt):
			if e.Conn != info.Conn {
				req = inside
				insideConns[e.Conn] = true
			}
		case e.Conn == info.Conn:
			req = held
		case insideConns[e.Conn] && e.At.Before(insideDone):
			req = inside
		}
		n[req]++
		out = append(out, TimelineEntry{Request: req, N: n[req], SQL: e.Fingerprint, Raw: e.SQL, Tag: e.Tag, Ms: float64(e.At.Sub(start).Microseconds()) / 1000})
	}
	out = append(out, markers...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Ms < out[j].Ms })
	return out
}
