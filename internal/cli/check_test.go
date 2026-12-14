package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nahoomg/raceproof/internal/explore"
)

func TestAC6_4_ExitCodes(t *testing.T) {
	cases := []struct {
		verdict, failOn string
		want            bool
	}{
		{explore.VerdictRace, failOnRace, true},
		{explore.VerdictInconclusive, failOnRace, false},
		{explore.VerdictNoRaceFound, failOnRace, false},
		{explore.VerdictRace, failOnInconclusive, true},
		{explore.VerdictInconclusive, failOnInconclusive, true},
		{explore.VerdictNoRaceFound, failOnInconclusive, false},
		{explore.VerdictRace, failOnNever, false},
		{explore.VerdictInconclusive, failOnNever, false},
	}
	for _, c := range cases {
		if got := fails(c.verdict, c.failOn); got != c.want {
			t.Errorf("fails(%s, %s) = %v, want %v", c.verdict, c.failOn, got, c.want)
		}
	}
	for _, args := range [][]string{
		{"check", "--fail-on", "sometimes"},
		{"check", "--write", "html=x"},
		{"check", "--write", "json="},
		{"check", "--confirm", "-1"},
		{"check", "extra"},
	} {
		if code, _, _ := run(t, args...); code != ExitUsage {
			t.Errorf("%v: exit %d, want %d", args, code, ExitUsage)
		}
	}
}

// minimalConfig writes a config whose endpoint is "only". Nothing in it is
// started: these tests stop before the session.
func minimalConfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "raceproof.toml")
	text := `version = 1
[database]
url = "postgres://postgres@127.0.0.1:1/x"
[app]
command = ["true"]
ready_url = "http://127.0.0.1:1/"
base_url = "http://127.0.0.1:1"
[[endpoint]]
name = "only"
path = "/"
`
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAC7_2_ReplayUnknownEndpointExits2(t *testing.T) {
	cfg := minimalConfig(t)
	code, _, stderr := run(t, "replay", "gone@2", "--config", cfg)
	if code != ExitUsage || !strings.Contains(stderr, `endpoint "gone" isn't in`) {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
	for _, args := range [][]string{{"replay"}, {"replay", "only"}, {"replay", "only@0"}, {"replay", "only@x"}, {"replay", "a@1", "b@1"}} {
		if code, _, _ := run(t, append(args, "--config", cfg)...); code != ExitUsage {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

func TestParseID(t *testing.T) {
	cases := map[string][3]any{
		"redeem-naive@2": {"redeem-naive", 1, 2},
		"pair@3:r2":      {"pair", 2, 3},
		"odd@name@4":     {"odd@name", 1, 4},
	}
	for id, want := range cases {
		name, held, k, ok := explore.ParseID(id)
		if !ok || name != want[0] || held != want[1] || k != want[2] {
			t.Errorf("ParseID(%q) = %q %d %d %v", id, name, held, k, ok)
		}
	}
}
