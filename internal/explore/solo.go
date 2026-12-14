package explore

import (
	"context"
	"sort"
	"time"

	"github.com/nahoomg/raceproof/internal/app"
	"github.com/nahoomg/raceproof/internal/config"
	"github.com/nahoomg/raceproof/internal/wire"
)

// Skip and inconclusive reasons (SPEC §6.7).
const (
	ReasonSoloFailed       = "solo-failed"
	ReasonSoloTimeout      = "solo-timeout"
	ReasonNoStatements     = "no-statements"
	ReasonUnstableBaseline = "unstable-baseline"
	ReasonBudget           = "budget"
	ReasonDiverged         = "diverged"
	ReasonHoldNotReached   = "hold-not-reached"
	ReasonRequestTimeout   = "request-timeout"
)

// Statement is one statement of a trace.
type Statement struct {
	N           int
	SQL         string // as the app sent it
	Fingerprint string // normalized, literals as ?
	Tag         string
	InTx        bool
}

// Trace is a request's solo run.
type Trace struct {
	Response   app.Response
	Statements []Statement
}

// AppRequest converts a config request.
func AppRequest(r config.Request) app.Request {
	return app.Request{Method: r.Method, Path: r.Path, Headers: r.Headers, Body: r.Body}
}

// Calibrate watches the idle app for the idle window and marks every
// statement fingerprint it runs as noise (AC3.1). It returns them, sorted.
func (s *Session) Calibrate(ctx context.Context) ([]string, error) {
	mark := s.Proxy.Mark()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(s.Timing.IdleWindow):
	}
	seen := map[string]bool{}
	for _, e := range s.Proxy.Events(mark) {
		seen[e.Fingerprint] = true
	}
	noise := make([]string, 0, len(seen))
	for f := range seen {
		noise = append(noise, f)
	}
	sort.Strings(noise)
	s.Proxy.SetNoise(noise)
	s.noise = seen
	return noise, nil
}

// IsNoise reports whether a fingerprint was seen while the app was idle.
func (s *Session) IsNoise(fp string) bool { return s.noise[fp] }

// waitQuiet waits until the proxy has recorded no new event for the quiet
// period, for at most MaxQuiet.
func (s *Session) waitQuiet(ctx context.Context) {
	deadline := time.Now().Add(s.Timing.MaxQuiet)
	last := s.Proxy.Mark()
	lastChange := time.Now()
	for {
		if time.Since(lastChange) >= s.Timing.Quiet || time.Now().After(deadline) || ctx.Err() != nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
		if m := s.Proxy.Mark(); m != last {
			last, lastChange = m, time.Now()
		}
	}
}

// statements turns events into numbered, non-noise statements.
func (s *Session) statements(events []wire.Event) []Statement {
	var out []Statement
	for _, e := range events {
		if s.noise[e.Fingerprint] {
			continue
		}
		out = append(out, Statement{N: len(out) + 1, SQL: e.SQL, Fingerprint: e.Fingerprint, Tag: e.Tag, InTx: e.InTx})
	}
	return out
}

// Solo resets the database and sends one request alone (AC3.2). The reason
// is set when the endpoint must be skipped (AC3.3).
func (s *Session) Solo(ctx context.Context, r config.Request) (Trace, string, error) {
	if err := s.Reset(ctx); err != nil {
		return Trace{}, "", err
	}
	mark := s.Proxy.Mark()
	resp := s.Client.Send(ctx, AppRequest(r))
	if err := ctx.Err(); err != nil {
		return Trace{}, "", err
	}
	s.waitQuiet(ctx)
	tr := Trace{Response: resp, Statements: s.statements(s.Proxy.Events(mark))}
	switch {
	case resp.Timeout:
		return tr, ReasonSoloTimeout, nil
	case resp.Err != nil || resp.Status >= 500:
		return tr, ReasonSoloFailed, nil
	case len(tr.Statements) == 0:
		return tr, ReasonNoStatements, nil
	}
	return tr, "", nil
}
