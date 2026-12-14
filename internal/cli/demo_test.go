package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/nahoomg/raceproof/internal/apptest"
	"github.com/nahoomg/raceproof/internal/demo"
	"github.com/nahoomg/raceproof/internal/pgtemp"
)

// The demo re-executes this test binary as the shop: TestMain serves it
// when RACEPROOF_TESTBED_ADDR is set.

func TestAC8_1_DemoMatchesExpected(t *testing.T) {
	apptest.NoOrphans(t)
	server := pgtemp.ForTest(t)
	start := time.Now()
	code, stdout, stderr := run(t, "demo", "--db", server)
	elapsed := time.Since(start)
	if code != ExitOK {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	for _, want := range []string{"✗ redeem-naive: race at hold points 2, 3, 4", "✓ signup-unique: no race found in 3 interleavings",
		"4 endpoints with a race, 3 with no race found, 0 inconclusive, 0 skipped"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("missing %q in\n%s", want, stdout)
		}
	}
	// TestAC8_3: well under a minute.
	if elapsed > 60*time.Second {
		t.Errorf("TestAC8_3: the demo took %v", elapsed)
	}
}

func TestAC8_3_DemoUnder60Seconds(t *testing.T) {
	apptest.NoOrphans(t)
	server := pgtemp.ForTest(t)
	start := time.Now()
	code, _, stderr := run(t, "demo", "--db", server, "--json")
	if code != ExitOK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if d := time.Since(start); d > 60*time.Second {
		t.Errorf("the demo took %v, more than 60s", d)
	}
}

func TestAC8_1_DemoMismatchExits4(t *testing.T) {
	apptest.NoOrphans(t)
	server := pgtemp.ForTest(t)
	saved := demo.Expected["redeem-locked"]
	demo.Expected["redeem-locked"] = []string{"race"}
	defer func() { demo.Expected["redeem-locked"] = saved }()
	code, _, stderr := run(t, "demo", "--db", server)
	if code != ExitInternal || !strings.Contains(stderr, "the demo didn't reproduce; please open an issue") || !strings.Contains(stderr, "redeem-locked") {
		t.Fatalf("exit %d, stderr:\n%s", code, stderr)
	}
}

func TestAC8_2_NoBinariesExits3(t *testing.T) {
	t.Setenv("PATH", "")
	saved := pgtemp.BinGlob
	pgtemp.BinGlob = "/nonexistent/*/bin"
	defer func() { pgtemp.BinGlob = saved }()
	code, stdout, stderr := run(t, "demo")
	if code != ExitEnv || !strings.Contains(stderr, "docker run --rm -d --name raceproof-demo") || stdout != "" {
		t.Fatalf("exit %d\nstdout %q\nstderr %q", code, stdout, stderr)
	}
}
