package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nahoomg/raceproof/internal/explore"
	"github.com/nahoomg/raceproof/internal/report"
)

// runReplay runs one interleaving again (§6.9, AC7.2). It exits 1 when the
// race reproduced and 0 when it didn't.
func runReplay(e *env, args []string) error {
	fs := newFlags(e, "replay")
	var cf commonFlags
	cf.register(fs, false)
	fs.BoolVar(&cf.allowRemoteDB, "allow-remote-db", false, "allow a database host that isn't local")
	fs.IntVar(&cf.maxRows, "max-rows", 0, "raise the size guard's row limit")
	rest, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return usageErr("replay takes one interleaving ID, such as redeem-naive@2")
	}
	id := rest[0]
	name, held, k, ok := explore.ParseID(id)
	if !ok {
		return usageErr("%q isn't an interleaving ID; IDs look like redeem-naive@2", id)
	}
	cfg, err := loadConfig(cf.config)
	if err != nil {
		return err
	}
	ep, ok := cfg.Endpoint(name)
	if !ok {
		return usageErr("endpoint %q isn't in %s", name, cfg.Path)
	}
	lastPath := filepath.Join(cfg.Dir, runDirName, "last.json")
	switch data, err := os.ReadFile(filepath.Clean(lastPath)); {
	case errors.Is(err, os.ErrNotExist):
		fmt.Fprintf(e.stderr, "raceproof: no %s yet; replaying %s from its ID\n", lastPath, id)
	case err != nil:
		return &ExitError{Code: ExitEnv, Err: err}
	default:
		last, err := report.Parse(data)
		if err != nil {
			return &ExitError{Code: ExitEnv, Err: fmt.Errorf("%s: %w", lastPath, err)}
		}
		if _, il := last.Find(id); il == nil {
			fmt.Fprintf(e.stderr, "raceproof: %s isn't in %s; replaying it anyway\n", id, lastPath)
		}
	}
	cfg.Endpoints = cfg.Endpoints[:0]
	cfg.Endpoints = append(cfg.Endpoints, ep)

	ctx, stop := signalContext()
	defer stop()
	log := newLogger(e.stderr, cf.verbose)
	s, err := openSession(ctx, e, cfg, &cf, log)
	if err != nil {
		return err
	}
	defer s.Close()
	res, il, err := s.Replay(ctx, ep, held, k)
	if err != nil {
		return sessionErr(ctx, err)
	}
	opts := reportOptions(e, cfg, cf.showValues, true)
	if il == nil {
		fmt.Fprintf(e.stdout, "%s: can't replay: %s %s\n", id, res.Verdict, res.Reason)
		return nil
	}
	rep := report.BuildEndpoint(res, opts)
	if err := report.Timeline(e.stdout, &rep, &rep.Interleavings[0], opts); err != nil {
		return err
	}
	if il.Result == explore.ResultRace {
		return &ExitError{Code: ExitFailed, Err: errSilent}
	}
	return nil
}
