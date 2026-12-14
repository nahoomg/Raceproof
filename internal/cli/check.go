package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/nahoomg/raceproof/internal/explore"
)

func runCheck(e *env, args []string) error {
	fs := newFlags(e, "check")
	var cf commonFlags
	cf.register(fs, true)
	fs.BoolVar(&cf.allowRemoteDB, "allow-remote-db", false, "allow a database host that isn't local")
	fs.IntVar(&cf.maxRows, "max-rows", 0, "raise the size guard's row limit")
	confirm := fs.Int("confirm", 2, "extra runs that must reproduce a difference")
	budget := fs.Int("budget", 300, "seconds after which the remaining endpoints are skipped")
	rest, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usageErr("check takes no arguments")
	}
	if *confirm < 0 || *budget < 0 {
		return usageErr("--confirm and --budget can't be negative")
	}
	cfg, err := loadConfig(cf.config)
	if err != nil {
		return err
	}
	if err := selectEndpoints(cfg, cf.endpoints); err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()
	log := newLogger(e.stderr, cf.verbose)
	s, err := openSession(ctx, e, cfg, &cf, log)
	if err != nil {
		return err
	}
	defer s.Close()
	run, err := s.Check(ctx, cfg.Endpoints, explore.Check{Confirm: *confirm, Budget: time.Duration(*budget) * time.Second})
	if err != nil {
		return sessionErr(ctx, err)
	}
	writeSummary(e, run)
	if run.Verdict == explore.VerdictRace {
		return &ExitError{Code: ExitFailed, Err: errSilent}
	}
	return nil
}

// writeSummary prints one line per endpoint: its verdict and hold points.
func writeSummary(e *env, run *explore.Run) {
	for _, ep := range run.Endpoints {
		fmt.Fprintf(e.stdout, "%s: %s\n", ep.Name, endpointLine(ep))
	}
	c := run.Counts
	fmt.Fprintf(e.stdout, "\n%d race, %d no race found, %d inconclusive, %d skipped (%.1fs)\n",
		c[explore.VerdictRace], c[explore.VerdictNoRaceFound], c[explore.VerdictInconclusive], c[explore.VerdictSkipped], run.Seconds)
}

func endpointLine(ep *explore.Endpoint) string {
	switch ep.Verdict {
	case explore.VerdictSkipped:
		return "skipped (" + ep.Reason + ")"
	case explore.VerdictNoRaceFound:
		return fmt.Sprintf("no race found in %d interleavings", len(ep.Interleavings))
	}
	var parts []string
	for _, il := range ep.Interleavings {
		if il.Result == explore.ResultSame {
			continue
		}
		p := holdName(il)
		switch il.Result {
		case explore.ResultFlaky:
			p += fmt.Sprintf(" flaky (%d of %d runs)", il.DifferingRuns, il.Runs)
		case explore.ResultInconclusive:
			p += " " + il.Reason
		}
		parts = append(parts, p)
	}
	return ep.Verdict + " at " + strings.Join(parts, ", ")
}

func holdName(il *explore.Interleave) string {
	if il.Held == 2 {
		return fmt.Sprintf("hold %d (request 2 held)", il.After)
	}
	return fmt.Sprintf("hold %d", il.After)
}
