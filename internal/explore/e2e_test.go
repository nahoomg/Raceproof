package explore_test

import (
	"bytes"
	"context"
	"regexp"
	"testing"

	"github.com/nahoomg/raceproof/internal/apptest"
	"github.com/nahoomg/raceproof/internal/cli"
	"github.com/nahoomg/raceproof/internal/dbstate"
	"github.com/nahoomg/raceproof/internal/explore"
)

const wantSummary = `redeem-naive: race at hold 2, hold 3, hold 4
redeem-naive-simple: race at hold 2, hold 3, hold 4
redeem-locked: no race found in 4 interleavings
redeem-atomic: no race found in 3 interleavings
redeem-autocommit: race at hold 1
signup-naive: race at hold 2, hold 3
signup-unique: no race found in 3 interleavings

4 race, 3 no race found, 0 inconclusive, 0 skipped`

var seconds = regexp.MustCompile(` \([0-9.]+s\)\n$`)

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

	var outs []string
	for range 2 {
		var stdout, stderr bytes.Buffer
		code := cli.Main([]string{"raceproof", "check", "--config", cfg.Path}, &stdout, &stderr)
		if code != 1 {
			t.Fatalf("exit %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
		}
		out := seconds.ReplaceAllString(stdout.String(), "")
		if out != wantSummary {
			t.Fatalf("summary\n%s\nwant\n%s", out, wantSummary)
		}
		outs = append(outs, out)
	}
	if outs[0] != outs[1] {
		t.Errorf("the two runs differ")
	}

	after, err := admin.Raw(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !after.Equal(before) {
		t.Error("the database doesn't match its baseline after check")
	}
}
