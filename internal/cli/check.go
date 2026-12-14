package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nahoomg/raceproof/internal/config"
	"github.com/nahoomg/raceproof/internal/dbstate"
	"github.com/nahoomg/raceproof/internal/explore"
	"github.com/nahoomg/raceproof/internal/report"
)

// Fail-on policies (AC6.4).
const (
	failOnRace         = "race"
	failOnInconclusive = "inconclusive"
	failOnNever        = "never"
)

// output is how a report is shown.
type output struct {
	json    bool
	writes  multiFlag
	noColor bool
}

func runCheck(e *env, args []string) error {
	fs := newFlags(e, "check")
	var cf commonFlags
	cf.register(fs, true)
	fs.BoolVar(&cf.allowRemoteDB, "allow-remote-db", false, "allow a database host that isn't local")
	fs.IntVar(&cf.maxRows, "max-rows", 0, "raise the size guard's row limit")
	confirm := fs.Int("confirm", 2, "extra runs that must reproduce a difference")
	budget := fs.Int("budget", 300, "seconds after which the remaining endpoints are skipped")
	failOn := fs.String("fail-on", failOnRace, "exit 1 on: race, inconclusive or never")
	var out output
	fs.BoolVar(&out.json, "json", false, "print the JSON report instead of the text report")
	fs.Var(&out.writes, "write", "write a report: json=PATH or markdown=PATH (repeatable)")
	fs.BoolVar(&out.noColor, "no-color", false, "no colour in the text report")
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
	switch *failOn {
	case failOnRace, failOnInconclusive, failOnNever:
	default:
		return usageErr("--fail-on must be race, inconclusive or never, not %q", *failOn)
	}
	writes, err := parseWrites(out.writes)
	if err != nil {
		return err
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
	opts := reportOptions(e, cfg, cf.showValues, out.noColor)
	rep := report.Build(run, opts)
	if err := writeReports(cfg, rep, opts, writes); err != nil {
		return err
	}
	if out.json {
		_, _ = e.stdout.Write(report.JSON(rep, opts))
	} else if err := report.Text(e.stdout, rep, opts); err != nil {
		return err
	}
	if fails(run.Verdict, *failOn) {
		return &ExitError{Code: ExitFailed, Err: errSilent}
	}
	return nil
}

// fails applies the --fail-on policy to the overall verdict (AC6.4).
func fails(verdict, failOn string) bool {
	switch failOn {
	case failOnNever:
		return false
	case failOnInconclusive:
		return verdict == explore.VerdictRace || verdict == explore.VerdictInconclusive
	}
	return verdict == explore.VerdictRace
}

type writeTarget struct{ format, path string }

func parseWrites(ws []string) ([]writeTarget, error) {
	var out []writeTarget
	for _, w := range ws {
		format, path, ok := strings.Cut(w, "=")
		if !ok || path == "" || (format != "json" && format != "markdown") {
			return nil, usageErr("--write takes json=PATH or markdown=PATH, not %q", w)
		}
		out = append(out, writeTarget{format, path})
	}
	return out, nil
}

// reportOptions are the report settings for this run.
func reportOptions(e *env, cfg *config.Config, showValues, noColor bool) report.Options {
	return report.Options{
		Version:    version,
		ShowValues: showValues,
		Color:      !noColor && os.Getenv("NO_COLOR") == "" && isTerminal(e.stdout),
		Secrets:    []string{dbstate.Password(cfg.Database.URL)},
	}
}

// writeReports writes .raceproof/last.json and every --write target.
func writeReports(cfg *config.Config, rep *report.Report, opts report.Options, writes []writeTarget) error {
	runDir, err := ensureRunDir(cfg)
	if err != nil {
		return err
	}
	data := report.JSON(rep, opts)
	if err := os.WriteFile(filepath.Join(runDir, "last.json"), data, 0o600); err != nil {
		return &ExitError{Code: ExitEnv, Err: err}
	}
	for _, w := range writes {
		content := data
		if w.format == "markdown" {
			content = []byte(report.Markdown(rep, opts))
		}
		if err := os.WriteFile(w.path, content, 0o600); err != nil {
			return &ExitError{Code: ExitEnv, Err: fmt.Errorf("writing the %s report: %w", w.format, err)}
		}
	}
	return nil
}

// isTerminal reports whether w is a character device.
func isTerminal(w any) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}
