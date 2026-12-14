package report

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nahoomg/raceproof/internal/config"
	"github.com/nahoomg/raceproof/internal/dbstate"
	"github.com/nahoomg/raceproof/internal/explore"
)

var update = flag.Bool("update", false, "rewrite the golden files")

const (
	sel    = "SELECT balance_cents FROM gift_cards WHERE code = $1"
	selRaw = "SELECT balance_cents FROM gift_cards WHERE code = 'GIFT50'"
	selFP  = "SELECT balance_cents FROM gift_cards WHERE code = ?"
	upd    = "UPDATE gift_cards SET balance_cents = $1 WHERE code = $2"
	ins    = "INSERT INTO orders (card_code, amount_cents) VALUES ($1, $2)"
)

func st(n int, fp, raw, tag string) explore.Statement {
	if raw == "" {
		raw = fp
	}
	return explore.Statement{N: n, SQL: raw, Fingerprint: fp, Tag: tag, InTx: true}
}

// fixture is a run shaped like the testbed's, plus an inconclusive and a
// skipped endpoint, with a secret header and inlined values.
func fixture() *explore.Run {
	trace := []explore.Statement{
		st(1, "begin", "", "BEGIN"),
		st(2, selFP, selRaw, "SELECT 1"),
		st(3, upd, "", "UPDATE 1"),
		st(4, ins, "", "INSERT 0 1"),
		st(5, "commit", "", "COMMIT"),
	}
	timeline := []explore.TimelineEntry{
		{Request: 1, N: 1, SQL: "begin", Tag: "BEGIN", Ms: 0.4},
		{Request: 1, N: 2, SQL: selFP, Raw: selRaw, Tag: "SELECT 1", Ms: 0.9},
		{Request: 1, Marker: explore.MarkHold, Ms: 1.0},
		{Request: 2, N: 1, SQL: "begin", Tag: "BEGIN", Ms: 1.6},
		{Request: 2, N: 2, SQL: selFP, Raw: selRaw, Tag: "SELECT 1", Ms: 2.1},
		{Request: 2, N: 3, SQL: upd, Tag: "UPDATE 1", Ms: 2.5},
		{Request: 2, N: 4, SQL: ins, Tag: "INSERT 0 1", Ms: 2.9},
		{Request: 2, N: 5, SQL: "commit", Tag: "COMMIT", Ms: 3.6},
		{Request: 2, Marker: explore.MarkResponse, Status: 200, Ms: 4.0},
		{Request: 1, Marker: explore.MarkRelease, Ms: 4.1},
		{Request: 1, N: 3, SQL: upd, Tag: "UPDATE 1", Ms: 4.5},
		{Request: 1, N: 4, SQL: ins, Tag: "INSERT 0 1", Ms: 4.9},
		{Request: 1, N: 5, SQL: "commit", Tag: "COMMIT", Ms: 5.3},
		{Request: 1, Marker: explore.MarkResponse, Status: 200, Ms: 5.7},
	}
	diff := []dbstate.TableDiff{{Table: "public.orders", SerialRows: 1, Rows: 2, Added: []string{"∗\tGIFT50\t5000\t∗"}}}
	race := func(k int, waited bool) *explore.Interleave {
		il := &explore.Interleave{ID: explore.InterleaveID("redeem-naive", 1, k), Held: 1, After: k, SQL: trace[k-1].Fingerprint,
			WaitedForLock: waited, Statuses: [2]int{200, 200}, Result: explore.ResultRace, Runs: 3, DifferingRuns: 3,
			Diff: diff, Hints: []string{"H4"}, HeldTrace: trace}
		if k == 2 {
			il.Hints = []string{"H1"}
			il.Timeline = timeline
		}
		return il
	}
	same := func(name string, k int, statuses [2]int, waited bool) *explore.Interleave {
		return &explore.Interleave{ID: explore.InterleaveID(name, 1, k), Held: 1, After: k, SQL: trace[k-1].Fingerprint,
			WaitedForLock: waited, Statuses: statuses, Result: explore.ResultSame, Runs: 1, HeldTrace: trace}
	}
	headers := map[string]string{"Authorization": "Bearer hunter2", "X-Api-Key": "k-123", "Content-Type": "application/json"}
	return &explore.Run{
		ServerVersion: "19.1",
		Seconds:       1.43,
		Verdict:       explore.VerdictRace,
		Counts:        map[string]int{"race": 1, "no-race-found": 1, "inconclusive": 1, "skipped": 1},
		Endpoints: []*explore.Endpoint{
			{
				Name: "redeem-locked", Verdict: explore.VerdictNoRaceFound,
				Requests:   []config.Request{{Method: "POST", Path: "/redeem/locked?code=GIFT50&amount=5000"}},
				SoloStatus: 200, SerialStatuses: [][2]int{{200, 409}}, NoiseColumns: []string{"public.orders.created_at"},
				Statements: trace,
				Interleavings: []*explore.Interleave{
					same("redeem-locked", 1, [2]int{409, 200}, false),
					same("redeem-locked", 2, [2]int{200, 409}, true),
				},
			},
			{
				Name: "redeem-naive", Verdict: explore.VerdictRace,
				Requests:   []config.Request{{Method: "POST", Path: "/redeem/naive?code=GIFT50&amount=5000", Headers: headers}},
				SoloStatus: 200, SerialStatuses: [][2]int{{200, 409}}, NoiseColumns: []string{"public.orders.created_at"},
				Statements: trace, Hints: []string{"H1"},
				Interleavings: []*explore.Interleave{
					same("redeem-naive", 1, [2]int{409, 200}, false),
					race(2, false), race(3, true), race(4, true),
				},
			},
			{
				Name: "apply-coupon", Verdict: explore.VerdictInconclusive,
				Requests:   []config.Request{{Method: "POST", Path: "/coupon"}},
				SoloStatus: 200, SerialStatuses: [][2]int{{200, 409}},
				Statements: trace[:3],
				Interleavings: []*explore.Interleave{
					same("apply-coupon", 1, [2]int{409, 200}, false),
					{ID: "apply-coupon@2", Held: 1, After: 2, SQL: selFP, Result: explore.ResultInconclusive, Reason: explore.ReasonRequestTimeout, Runs: 1, HeldTrace: trace},
				},
			},
			{
				Name: "export", Verdict: explore.VerdictSkipped, Reason: explore.ReasonBudget,
				Requests: []config.Request{{Method: "GET", Path: "/export"}},
			},
		},
	}
}

var opts = Options{Version: "1.0.0", Secrets: []string{"s3cret-pw"}}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatalf("%v (run go test ./internal/report -update)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file:\n%s", name, got)
	}
}

func TestAC6_1_TextReportGolden(t *testing.T) {
	var b bytes.Buffer
	if err := Text(&b, Build(fixture(), opts), opts); err != nil {
		t.Fatal(err)
	}
	golden(t, "report.txt", b.Bytes())
	out := b.String()
	// Races first, and each race's details.
	if !strings.HasPrefix(out, "✗ redeem-naive: race at hold points 2, 3, 4\n") {
		t.Errorf("the race isn't first:\n%s", out)
	}
	for _, want := range []string{
		"Request 1 was held after statement 2, SELECT balance_cents FROM gift_cards WHERE code = ?.",
		"One at a time, the statuses are 200 and 409. Interleaved, they're 200 and 200, in 3 runs out of 3.",
		"public.orders: 1 row → 2 rows",
		"Likely fix (H1): Lock the row you read",
		"Replay: raceproof replay redeem-naive@2",
		"✓ redeem-locked: no race found in 2 interleavings",
		"? apply-coupon: inconclusive: request-timeout at hold point 2",
		"- export: skipped: budget",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	if !strings.HasSuffix(out, "\n1 endpoint with a race, 1 with no race found, 1 inconclusive, 1 skipped, in 1.4s\n") {
		t.Errorf("summary line:\n%s", out)
	}
	if strings.Contains(out, "\x1b[") {
		t.Error("colour without Color")
	}
	b.Reset()
	colored := opts
	colored.Color = true
	_ = Text(&b, Build(fixture(), colored), colored)
	if !strings.Contains(b.String(), ansiRed) {
		t.Error("no colour with Color")
	}
}

func TestAC6_2_JSONReportGolden(t *testing.T) {
	data := JSON(Build(fixture(), opts), opts)
	golden(t, "report.json", data)
	var generic map[string]any
	if err := json.Unmarshal(data, &generic); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"schema", "tool", "server_version", "seconds", "verdict", "counts", "endpoints"} {
		if _, ok := generic[key]; !ok {
			t.Errorf("no %q", key)
		}
	}
	r, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	ep, il := r.Find("redeem-naive@3")
	if ep == nil || ep.Name != "redeem-naive" || !il.WaitedForLock || il.Reason != nil {
		t.Fatalf("Find: %+v %+v", ep, il)
	}
	if _, err := Parse([]byte(`{"schema": 2}`)); err == nil {
		t.Error("schema 2 parsed")
	}
}

func TestAC6_3_MarkdownMarkerAndMermaid(t *testing.T) {
	md := Markdown(Build(fixture(), opts), opts)
	golden(t, "report.md", []byte(md))
	if !strings.HasPrefix(md, Marker+"\n") {
		t.Errorf("first line isn't the marker")
	}
	if n := strings.Count(md, "```mermaid"); n != 1 {
		t.Errorf("%d Mermaid blocks, want 1 (one race endpoint)", n)
	}
	for _, want := range []string{
		"## raceproof: 1 endpoint with a race, out of 4",
		"| `redeem-naive` | ❌ race at hold points 2, 3, 4 | 4 |",
		"| `apply-coupon` | ⚠️ inconclusive: request-timeout at hold point 2 | 2 |",
		"### ❌ `redeem-naive`: race at hold point 2",
		"| `public.orders` | 1 row | 2 rows |",
		"  Note over R1: held by raceproof",
		"**Likely fix (H1):** lock the row you read",
		"Replay it locally: `raceproof replay redeem-naive@2`",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestMarkdownCap(t *testing.T) {
	run := fixture()
	il := run.Endpoints[1].Interleavings[1]
	long := strings.Repeat("x", 150)
	for range 2000 {
		il.Timeline = append(il.Timeline, explore.TimelineEntry{Request: 2, N: 9, SQL: long})
	}
	md := Markdown(Build(run, opts), opts)
	if n := len([]rune(md)); n > MaxMarkdown {
		t.Fatalf("%d characters", n)
	}
	if !strings.Contains(md, timelineOmitted) || strings.Contains(md, "```mermaid") {
		t.Error("the timeline wasn't dropped first")
	}
	if !strings.Contains(md, "Replay it locally") {
		t.Error("the race section was cut")
	}
}

func TestMermaidEscapes(t *testing.T) {
	if got := mermaidText("SELECT '#1'; --\nx"); got != "SELECT '#35;1'#59; -- x" {
		t.Errorf("got %q", got)
	}
}

var forbidden = regexp.MustCompile(`(?i)race-free|safe|proven safe|verified|guaranteed`)

// CheckWording fails when s contains a forbidden word (AC6.5).
func CheckWording(t *testing.T, format, s string) {
	t.Helper()
	if m := forbidden.FindString(s); m != "" {
		t.Errorf("%s report contains %q", format, m)
	}
}

func TestAC6_5_NoForbiddenWords(t *testing.T) {
	r := Build(fixture(), opts)
	var text bytes.Buffer
	_ = Text(&text, r, opts)
	CheckWording(t, "text", text.String())
	CheckWording(t, "JSON", string(JSON(r, opts)))
	CheckWording(t, "Markdown", Markdown(r, opts))
	ep, il := r.Find("redeem-naive@2")
	var tl bytes.Buffer
	_ = Timeline(&tl, ep, il, opts)
	CheckWording(t, "replay", tl.String())
	for _, h := range []string{"H1", "H2", "H3", "H4"} {
		CheckWording(t, h, strings.Join(BuildInterleaving(&explore.Interleave{Hints: []string{h}}, opts).HintText, ""))
	}
}

func TestAC6_6_Redaction(t *testing.T) {
	run := fixture()
	run.Endpoints[3].Requests[0].Path = "/export?pw=s3cret-pw"
	check := func(name string, o Options, wantValues bool) {
		r := Build(run, o)
		var text, tl bytes.Buffer
		_ = Text(&text, r, o)
		ep, il := r.Find("redeem-naive@2")
		_ = Timeline(&tl, ep, il, o)
		for format, out := range map[string]string{"text": text.String(), "json": string(JSON(r, o)), "markdown": Markdown(r, o), "replay": tl.String()} {
			for _, secret := range []string{"hunter2", "k-123", "s3cret-pw"} {
				if strings.Contains(out, secret) {
					t.Errorf("%s %s: contains %q", name, format, secret)
				}
			}
			if format == "json" && !strings.Contains(out, `"Content-Type": "application/json"`) {
				t.Errorf("%s json: an ordinary header was redacted", name)
			}
			if got := strings.Contains(out, "GIFT50'"); got != wantValues && format != "markdown" && format != "text" {
				t.Errorf("%s %s: literal shown = %v, want %v", name, format, got, wantValues)
			}
		}
	}
	check("default", opts, false)
	sv := opts
	sv.ShowValues = true
	check("show-values", sv, true)
	for _, h := range []string{"Authorization", "cookie", "Proxy-Authorization", "X-Auth-Token", "client_secret", "X-API-KEY"} {
		if !SecretHeader(h) {
			t.Errorf("%s isn't secret", h)
		}
	}
	if SecretHeader("Content-Type") {
		t.Error("Content-Type is secret")
	}
}
