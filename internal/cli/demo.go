package cli

import (
	"errors"
	"fmt"
	"os"

	"github.com/nahoomg/raceproof/internal/demo"
	"github.com/nahoomg/raceproof/internal/report"
)

// runDemo runs the testbed shop through raceproof (§4.7, AC8.1).
func runDemo(e *env, args []string) error {
	fs := newFlags(e, "demo")
	db := fs.String("db", "", "a superuser URL on a local Postgres server (default: a temporary cluster)")
	keep := fs.Bool("keep", false, "keep the demo database and the temporary cluster")
	asJSON := fs.Bool("json", false, "print the JSON report instead of the text report")
	noColor := fs.Bool("no-color", false, "no colour in the text report")
	verbose := fs.Bool("v", false, "print progress to stderr")
	rest, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usageErr("demo takes no arguments")
	}
	exe, err := os.Executable()
	if err != nil {
		return &ExitError{Code: ExitInternal, Err: err}
	}
	ctx, stop := signalContext()
	defer stop()
	res, err := demo.Run(ctx, demo.Options{DB: *db, Keep: *keep, Exe: exe, Log: newLogger(e.stderr, *verbose), Timing: testTiming})
	if errors.Is(err, demo.ErrNoServer) {
		fmt.Fprintln(e.stderr, demo.NoServerHelp)
		return &ExitError{Code: ExitEnv, Err: errSilent}
	}
	if err != nil {
		return sessionErr(ctx, err)
	}
	opts := report.Options{Version: version, Color: !*noColor && os.Getenv("NO_COLOR") == "" && isTerminal(e.stdout)}
	rep := report.Build(res.Run, opts)
	if *asJSON {
		_, _ = e.stdout.Write(report.JSON(rep, opts))
	} else if err := report.Text(e.stdout, rep, opts); err != nil {
		return err
	}
	if res.Kept != "" {
		fmt.Fprintf(e.stderr, "raceproof: kept: %s\n", res.Kept)
	}
	if len(res.Mismatches) > 0 {
		for _, m := range res.Mismatches {
			fmt.Fprintf(e.stderr, "  %s\n", m)
		}
		return &ExitError{Code: ExitInternal, Err: errors.New("the demo didn't reproduce; please open an issue")}
	}
	return nil
}
