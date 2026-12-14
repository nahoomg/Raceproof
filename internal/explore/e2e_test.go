package explore_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/nahoomg/raceproof/internal/apptest"
	"github.com/nahoomg/raceproof/internal/cli"
	"github.com/nahoomg/raceproof/internal/dbstate"
	"github.com/nahoomg/raceproof/internal/explore"
	"github.com/nahoomg/raceproof/internal/report"
)

// raceEndpoints are the §12.2 endpoints with a race.
var raceEndpoints = []string{"redeem-naive", "redeem-naive-simple", "redeem-autocommit", "signup-naive"}

var forbidden = regexp.MustCompile(`(?i)race-free|safe|proven safe|verified|guaranteed`)

// normalize drops what may differ between two runs of the same check:
// timings (AC5.6). Noise-column values never reach the report. After the
// release both requests run at once, so the order of their events from
// then on is timing too: that part of each timeline is compared as a set,
// and everything up to the release in order.
func normalize(t *testing.T, data []byte) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	var walk func(any)
	walk = func(x any) {
		switch x := x.(type) {
		case map[string]any:
			for k, val := range x {
				if k == "seconds" || k == "ms" {
					x[k] = 0
				}
				walk(val)
				if k == "timeline" {
					sortAfterRelease(val.([]any))
				}
			}
		case []any:
			for _, val := range x {
				walk(val)
			}
		}
	}
	walk(v)
	out, _ := json.MarshalIndent(v, "", " ")
	return string(out)
}

func sortAfterRelease(events []any) {
	start := len(events)
	for i, e := range events {
		if e.(map[string]any)["marker"] == explore.MarkRelease {
			start = i + 1
		}
	}
	tail := events[start:]
	key := func(e any) string { b, _ := json.Marshal(e); return string(b) }
	sort.Slice(tail, func(i, j int) bool { return key(tail[i]) < key(tail[j]) })
}

func run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := cli.Main(append([]string{"raceproof"}, args...), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// TestE2E_Testbed follows SPEC §12.4: the shop runs as a child process
// (this test binary), and cli.Main runs check twice.
func TestE2E_Testbed(t *testing.T) {
	apptest.NoOrphans(t)
	cfg, dsn := explore.TestbedConfig(t)
	ctx := context.Background()
	admin, err := dbstate.Open(ctx, dbstate.Options{URL: dsn, Schemas: []string{"public"}})
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if err := admin.Introspect(ctx); err != nil {
		t.Fatal(err)
	}
	before, err := admin.Raw(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var jsons []string
	for i, name := range []string{"r1", "r2"} {
		jsonPath := filepath.Join(dir, name+".json")
		mdPath := filepath.Join(dir, name+".md")
		code, stdout, stderr := run(t, "check", "--config", cfg.Path, "--write", "json="+jsonPath, "--write", "markdown="+mdPath)
		if code != 1 {
			t.Fatalf("exit %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		data, err := os.ReadFile(jsonPath) //nolint:gosec // the test's own temp file
		if err != nil {
			t.Fatal(err)
		}
		md, err := os.ReadFile(mdPath) //nolint:gosec // the test's own temp file
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			checkJSON(t, data)
			checkMarkdown(t, string(md))
			for format, out := range map[string]string{"text": stdout, "json": string(data), "markdown": string(md)} {
				if m := forbidden.FindString(out); m != "" {
					t.Errorf("TestAC6_5: the %s report contains %q", format, m)
				}
			}
		}
		jsons = append(jsons, normalize(t, data))
	}
	if jsons[0] != jsons[1] {
		t.Errorf("AC5.6: the two JSON reports differ apart from timings")
	}
	after, err := admin.Raw(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !after.Equal(before) {
		t.Error("the database doesn't match its baseline after check")
	}
}

// checkJSON compares the JSON report with §12.2, hold point by hold point.
func checkJSON(t *testing.T, data []byte) {
	t.Helper()
	r, err := report.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if r.Verdict != "race" || r.Counts != (report.Counts{Race: 4, NoRaceFound: 3}) {
		t.Errorf("verdict %s counts %+v", r.Verdict, r.Counts)
	}
	want := map[string][]string{
		"redeem-naive":        {"same 409 200", "race 200 200", "race 200 200 waited", "race 200 200 waited"},
		"redeem-naive-simple": {"same 409 200", "race 200 200", "race 200 200 waited", "race 200 200 waited"},
		"redeem-locked":       {"same 409 200", "same 200 409 waited", "same 200 409 waited", "same 200 409 waited"},
		"redeem-atomic":       {"same 409 200", "same 200 409 waited", "same 200 409 waited"},
		"redeem-autocommit":   {"race 200 200", "same 200 409"},
		"signup-naive":        {"same 409 200", "race 200 200", "race 200 200"},
		"signup-unique":       {"same 409 200", "same 409 200", "same 200 409 waited"},
	}
	for _, ep := range r.Endpoints {
		var got []string
		for _, il := range ep.Interleavings {
			s := il.Result + " " + itoa(il.Statuses[0]) + " " + itoa(il.Statuses[1])
			if il.WaitedForLock {
				s += " waited"
			}
			got = append(got, s)
		}
		if strings.Join(got, "|") != strings.Join(want[ep.Name], "|") {
			t.Errorf("%s: %q, want %q", ep.Name, got, want[ep.Name])
		}
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// checkMarkdown is §12.4 step 5.
func checkMarkdown(t *testing.T, md string) {
	t.Helper()
	if !strings.HasPrefix(md, report.Marker+"\n") {
		t.Errorf("the Markdown report doesn't start with the marker")
	}
	if n := strings.Count(md, "```mermaid"); n != len(raceEndpoints) {
		t.Errorf("%d Mermaid blocks, want %d", n, len(raceEndpoints))
	}
	for _, name := range raceEndpoints {
		if !strings.Contains(md, "### ❌ `"+name+"`") {
			t.Errorf("no section for %s", name)
		}
	}
}

// TestAC7_2_ReplayReproduces replays redeem-naive@2 after a check.
func TestAC7_2_ReplayReproduces(t *testing.T) {
	apptest.NoOrphans(t)
	cfg, _ := explore.TestbedConfig(t)
	if code, out, errs := run(t, "check", "--config", cfg.Path, "--endpoint", "redeem-naive", "--confirm", "0"); code != 1 {
		t.Fatalf("check exit %d\n%s\n%s", code, out, errs)
	}
	code, out, errs := run(t, "replay", "redeem-naive@2", "--config", cfg.Path)
	if code != 1 {
		t.Fatalf("replay exit %d, want 1\n%s\n%s", code, out, errs)
	}
	for _, want := range []string{"-- held by raceproof --", "-- released --", "One at a time: 200 and 409. Interleaved: 200 and 200.", "public.orders: 1 row → 2 rows"} {
		if !strings.Contains(out, want) {
			t.Errorf("replay output lacks %q:\n%s", want, out)
		}
	}
	// Hold 1 doesn't race: replay exits 0.
	if code, out, errs := run(t, "replay", "redeem-naive@1", "--config", cfg.Path); code != 0 {
		t.Fatalf("replay @1 exit %d, want 0\n%s\n%s", code, out, errs)
	}
}

// TestAC5_6_TwoRunsSameJSON runs check twice in one session and compares
// the JSON reports apart from timings.
func TestAC5_6_TwoRunsSameJSON(t *testing.T) {
	cfg, _ := explore.TestbedConfig(t)
	s := explore.OpenSession(t, cfg, explore.FastTiming())
	var outs []string
	for range 2 {
		r, err := s.Check(context.Background(), cfg.Endpoints, explore.Check{Confirm: 2})
		if err != nil {
			t.Fatal(err)
		}
		opts := report.Options{Version: "test"}
		outs = append(outs, normalize(t, report.JSON(report.Build(r, opts), opts)))
	}
	if outs[0] != outs[1] {
		t.Errorf("the two reports differ:\n%s\n---\n%s", outs[0], outs[1])
	}
}
