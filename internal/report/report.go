// Package report turns a check's results into the JSON report (schema 1),
// the text report and the Markdown PR comment (SPEC §4.4, §4.5, §6.9).
package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/nahoomg/raceproof/internal/explore"
	"github.com/nahoomg/raceproof/internal/hints"
)

// Options control what a report shows.
type Options struct {
	Version    string
	ShowValues bool     // show SQL literals and row values
	Color      bool     // ANSI colour in the text report
	Secrets    []string // strings to scrub from every output, such as the database password
}

// Report is the JSON report, schema 1.
type Report struct {
	Schema        int        `json:"schema"`
	Tool          Tool       `json:"tool"`
	ServerVersion string     `json:"server_version"`
	Seconds       float64    `json:"seconds"`
	Verdict       string     `json:"verdict"`
	Counts        Counts     `json:"counts"`
	Endpoints     []Endpoint `json:"endpoints"`
}

// Tool names the program that wrote the report.
type Tool struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Counts are the endpoints per verdict, in a fixed order.
type Counts struct {
	Race         int `json:"race"`
	NoRaceFound  int `json:"no-race-found"`
	Inconclusive int `json:"inconclusive"`
	Skipped      int `json:"skipped"`
}

// Request is one configured request. Secret header values are redacted.
type Request struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers,omitempty"`
}

// Endpoint is one endpoint's results.
type Endpoint struct {
	Name           string         `json:"name"`
	Verdict        string         `json:"verdict"`
	Reason         *string        `json:"reason"`
	Requests       []Request      `json:"requests"`
	SoloStatus     int            `json:"solo_status"`
	SerialStatuses [][2]int       `json:"serial_statuses"`
	NoiseColumns   []string       `json:"noise_columns"`
	Statements     []Statement    `json:"statements"`
	Statements2    []Statement    `json:"statements_2,omitempty"`
	Hints          []string       `json:"hints"`
	Interleavings  []Interleaving `json:"interleavings"`
}

// Statement is one statement of a request's solo trace.
type Statement struct {
	N    int    `json:"n"`
	SQL  string `json:"sql"`
	Tag  string `json:"tag"`
	InTx bool   `json:"in_tx"`
}

// Interleaving is one hold point's results.
type Interleaving struct {
	ID            string      `json:"id"`
	Held          int         `json:"held"`
	After         int         `json:"after"`
	SQL           string      `json:"sql"`
	WaitedForLock bool        `json:"waited_for_lock"`
	Pipelined     bool        `json:"pipelined"`
	Statuses      [2]int      `json:"statuses"`
	Result        string      `json:"result"`
	Reason        *string     `json:"reason"`
	Runs          int         `json:"runs"`
	DifferingRuns int         `json:"differing_runs"`
	Diff          []TableDiff `json:"diff"`
	Hints         []string    `json:"hints"`
	Timeline      []Event     `json:"timeline"`
	// HintText is each hint's text, for the text and Markdown reports.
	HintText []string `json:"-"`
}

// TableDiff is one table that differs from the closest serial state. Its
// rows appear only with --show-values.
type TableDiff struct {
	Table      string   `json:"table"`
	SerialRows int      `json:"serial_rows"`
	Rows       int      `json:"rows"`
	Added      []string `json:"added,omitempty"`
	Removed    []string `json:"removed,omitempty"`
	Changed    int      `json:"changed_rows"` // rows present in both, with other values
}

// Event is one timeline line: a statement, or a marker.
type Event struct {
	Request int     `json:"request"`
	N       int     `json:"n,omitempty"`
	SQL     string  `json:"sql,omitempty"`
	Tag     string  `json:"tag,omitempty"`
	Ms      float64 `json:"ms"`
	Marker  string  `json:"marker,omitempty"`
	Status  int     `json:"status,omitempty"`
}

// Build turns a run into a report, applying the redaction rules (AC6.6).
func Build(run *explore.Run, opts Options) *Report {
	r := &Report{
		Schema:        1,
		Tool:          Tool{Name: "raceproof", Version: opts.Version},
		ServerVersion: run.ServerVersion,
		Seconds:       round(run.Seconds, 1),
		Verdict:       run.Verdict,
		Counts: Counts{
			Race:         run.Counts[explore.VerdictRace],
			NoRaceFound:  run.Counts[explore.VerdictNoRaceFound],
			Inconclusive: run.Counts[explore.VerdictInconclusive],
			Skipped:      run.Counts[explore.VerdictSkipped],
		},
		Endpoints: []Endpoint{},
	}
	for _, ep := range run.Endpoints {
		r.Endpoints = append(r.Endpoints, BuildEndpoint(ep, opts))
	}
	return r
}

// BuildEndpoint turns one endpoint's results into its report entry.
func BuildEndpoint(ep *explore.Endpoint, opts Options) Endpoint {
	e := Endpoint{
		Name:           ep.Name,
		Verdict:        ep.Verdict,
		Reason:         optional(ep.Reason),
		SoloStatus:     ep.SoloStatus,
		SerialStatuses: ep.SerialStatuses,
		NoiseColumns:   append([]string{}, ep.NoiseColumns...),
		Statements:     statements(ep.Statements, opts),
		Statements2:    statements(ep.Statements2, opts),
		Hints:          append([]string{}, ep.Hints...),
		Interleavings:  []Interleaving{},
	}
	if e.SerialStatuses == nil {
		e.SerialStatuses = [][2]int{}
	}
	if len(ep.Statements2) == 0 {
		e.Statements2 = nil
	}
	for _, rq := range ep.Requests {
		e.Requests = append(e.Requests, Request{Method: rq.Method, Path: rq.Path, Headers: RedactHeaders(rq.Headers)})
	}
	for _, il := range ep.Interleavings {
		e.Interleavings = append(e.Interleavings, BuildInterleaving(il, opts))
	}
	return e
}

// BuildInterleaving turns one interleaving into its report entry.
func BuildInterleaving(il *explore.Interleave, opts Options) Interleaving {
	out := Interleaving{
		ID:            il.ID,
		Held:          il.Held,
		After:         il.After,
		SQL:           il.SQL,
		WaitedForLock: il.WaitedForLock,
		Pipelined:     il.Pipelined,
		Statuses:      il.Statuses,
		Result:        il.Result,
		Reason:        optional(il.Reason),
		Runs:          il.Runs,
		DifferingRuns: il.DifferingRuns,
		Diff:          []TableDiff{},
		Hints:         append([]string{}, il.Hints...),
		Timeline:      []Event{},
	}
	if opts.ShowValues && il.After >= 1 && il.After <= len(il.HeldTrace) {
		out.SQL = il.HeldTrace[il.After-1].SQL
	}
	for _, d := range il.Diff {
		td := TableDiff{Table: d.Table, SerialRows: d.SerialRows, Rows: d.Rows, Changed: min(len(d.Added), len(d.Removed))}
		if opts.ShowValues {
			td.Added, td.Removed = d.Added, d.Removed
		}
		out.Diff = append(out.Diff, td)
	}
	for _, t := range il.Timeline {
		ev := Event{Request: t.Request, N: t.N, SQL: t.SQL, Tag: t.Tag, Ms: round(t.Ms, 1), Marker: t.Marker, Status: t.Status}
		if opts.ShowValues && t.Raw != "" {
			ev.SQL = strings.Join(strings.Fields(t.Raw), " ")
		}
		out.Timeline = append(out.Timeline, ev)
	}
	stmts := make([]hints.Statement, len(il.HeldTrace))
	for i, st := range il.HeldTrace {
		stmts[i] = hints.Statement{SQL: st.Fingerprint, InTx: st.InTx}
	}
	for _, h := range il.Hints {
		out.HintText = append(out.HintText, hints.Text(h, stmts, il.After))
	}
	return out
}

func statements(sts []explore.Statement, opts Options) []Statement {
	out := []Statement{}
	for _, st := range sts {
		sql := st.Fingerprint
		if opts.ShowValues {
			sql = strings.Join(strings.Fields(st.SQL), " ")
		}
		out = append(out, Statement{N: st.N, SQL: sql, Tag: st.Tag, InTx: st.InTx})
	}
	return out
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func round(f float64, digits int) float64 {
	p := 1.0
	for range digits {
		p *= 10
	}
	return float64(int64(f*p+0.5)) / p
}

// JSON renders the report, indented, with secrets scrubbed.
func JSON(r *Report, opts Options) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(r) // a Report always encodes
	return []byte(scrubJSON(b.String(), opts.Secrets))
}

// Parse reads a JSON report.
func Parse(data []byte) (*Report, error) {
	var r Report
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	if r.Schema != 1 {
		return nil, fmt.Errorf("unsupported report schema %d", r.Schema)
	}
	return &r, nil
}

// Find returns the interleaving with the given ID, and its endpoint.
func (r *Report) Find(id string) (*Endpoint, *Interleaving) {
	for i := range r.Endpoints {
		ep := &r.Endpoints[i]
		for j := range ep.Interleavings {
			if ep.Interleavings[j].ID == id {
				return ep, &ep.Interleavings[j]
			}
		}
	}
	return nil, nil
}

// firstRace returns an endpoint's first race, or nil.
func (e *Endpoint) firstRace() *Interleaving {
	for i := range e.Interleavings {
		if e.Interleavings[i].Result == explore.ResultRace {
			return &e.Interleavings[i]
		}
	}
	return nil
}

// ordered returns the endpoints with races first, otherwise in config order.
func (r *Report) ordered() []*Endpoint {
	out := make([]*Endpoint, len(r.Endpoints))
	for i := range r.Endpoints {
		out[i] = &r.Endpoints[i]
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Verdict == explore.VerdictRace && out[j].Verdict != explore.VerdictRace
	})
	return out
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

func rows(n int) string { return plural(n, "row", "rows") }

// holdName names a hold point: "2", or "2 (request 2 held)".
func holdName(il *Interleaving) string {
	if il.Held == 2 {
		return fmt.Sprintf("%d (request 2 held)", il.After)
	}
	return fmt.Sprint(il.After)
}

// raceHolds lists the hold points whose result is a race.
func raceHolds(e *Endpoint) []string {
	var out []string
	for i := range e.Interleavings {
		if e.Interleavings[i].Result == explore.ResultRace {
			out = append(out, holdName(&e.Interleavings[i]))
		}
	}
	return out
}

// verdictPhrase is an endpoint's verdict in words, without decoration.
func verdictPhrase(e *Endpoint) string {
	switch e.Verdict {
	case explore.VerdictRace:
		h := raceHolds(e)
		if len(h) == 1 {
			return "race at hold point " + h[0]
		}
		return "race at hold points " + strings.Join(h, ", ")
	case explore.VerdictNoRaceFound:
		return "no race found in " + plural(len(e.Interleavings), "interleaving", "interleavings")
	case explore.VerdictSkipped:
		return "skipped: " + deref(e.Reason)
	}
	var parts []string
	for i := range e.Interleavings {
		il := &e.Interleavings[i]
		switch il.Result {
		case explore.ResultFlaky:
			parts = append(parts, fmt.Sprintf("flaky at hold point %s (%d of %d runs differed)", holdName(il), il.DifferingRuns, il.Runs))
		case explore.ResultInconclusive:
			parts = append(parts, fmt.Sprintf("%s at hold point %s", deref(il.Reason), holdName(il)))
		}
	}
	return "inconclusive: " + strings.Join(parts, ", ")
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// diffLine describes one table's difference: "1 row → 2 rows", or
// "1 row, 1 changed" when the count is the same.
func diffLine(d TableDiff) string {
	if d.SerialRows != d.Rows {
		s := rows(d.SerialRows) + " → " + rows(d.Rows)
		if d.Changed > 0 {
			s += fmt.Sprintf(", %d changed", d.Changed)
		}
		return s
	}
	return fmt.Sprintf("%s, %d changed", rows(d.Rows), d.Changed)
}

// statusPair formats two statuses, with "no response" for 0.
func statusPair(s [2]int) string {
	f := func(n int) string {
		if n == 0 {
			return "no response"
		}
		return fmt.Sprint(n)
	}
	return f(s[0]) + " and " + f(s[1])
}

func requestWord(n int) string { return fmt.Sprintf("Request %d", n) }

// heldAfter is the sentence that names the hold point.
func heldAfter(il *Interleaving, code func(string) string) string {
	return fmt.Sprintf("%s was held after statement %d, %s.", requestWord(il.Held), il.After, code(il.SQL))
}

// serialStatuses returns the statuses one at a time, request 1 first.
func serialStatuses(e *Endpoint) [2]int {
	if len(e.SerialStatuses) == 0 {
		return [2]int{}
	}
	return e.SerialStatuses[0]
}

// scrub replaces each secret with ****.
func scrub(s string, secrets []string) string {
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "****")
		}
	}
	return s
}

// scrubJSON also replaces each secret's JSON-escaped form.
func scrubJSON(s string, secrets []string) string {
	s = scrub(s, secrets)
	for _, sec := range secrets {
		if sec == "" {
			continue
		}
		b, _ := json.Marshal(sec)
		esc := strings.TrimSuffix(strings.TrimPrefix(string(b), `"`), `"`)
		if esc != sec {
			s = strings.ReplaceAll(s, esc, "****")
		}
	}
	return s
}

// RedactHeaders hides the values of secret headers (AC6.6): Authorization,
// Cookie, Proxy-Authorization and any name containing token, secret or key.
func RedactHeaders(h map[string]string) map[string]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string]string, len(h))
	for k, v := range h {
		if SecretHeader(k) {
			v = "[redacted]"
		}
		out[k] = v
	}
	return out
}

// SecretHeader reports whether a header's value must be redacted.
func SecretHeader(name string) bool {
	n := strings.ToLower(name)
	switch n {
	case "authorization", "cookie", "proxy-authorization":
		return true
	}
	return strings.Contains(n, "token") || strings.Contains(n, "secret") || strings.Contains(n, "key")
}
