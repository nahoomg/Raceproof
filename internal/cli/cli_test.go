package cli

import (
	"bytes"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := Main(append([]string{"raceproof"}, args...), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestCLIVersion(t *testing.T) {
	code, out, errOut := run(t, "version")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	re := regexp.MustCompile(`^raceproof dev \([^,]+, ` + regexp.QuoteMeta(runtime.Version()) + `\)\n$`)
	if !re.MatchString(out) {
		t.Fatalf("version output %q doesn't match %s", out, re)
	}
	if errOut != "" {
		t.Fatalf("stderr not empty: %q", errOut)
	}
}

func TestCLIUnknownCommandExits2(t *testing.T) {
	code, out, errOut := run(t, "frobnicate")
	if code != ExitUsage {
		t.Fatalf("exit %d, want %d", code, ExitUsage)
	}
	if out != "" {
		t.Fatalf("stdout not empty: %q", out)
	}
	if !strings.Contains(errOut, "unknown command") || !strings.Contains(errOut, "usage: raceproof") {
		t.Fatalf("stderr lacks usage: %q", errOut)
	}
	if code, _, _ := run(t); code != ExitUsage {
		t.Fatalf("no command: exit %d, want 2", code)
	}
	if code, _, _ := run(t, "version", "--bogus"); code != ExitUsage {
		t.Fatalf("bad flag: exit %d, want 2", code)
	}
}
