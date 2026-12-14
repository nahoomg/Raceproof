package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/nahoomg/raceproof/internal/config"
	"github.com/nahoomg/raceproof/internal/explore"
)

// runDirName is the run directory next to the config (SPEC §5).
const runDirName = ".raceproof"

// loadConfig reads the config file; errors exit 2.
func loadConfig(path string) (*config.Config, error) {
	cfg, err := config.Load(path, nil)
	if err != nil {
		var ce *config.Error
		if errors.As(err, &ce) {
			return nil, &ExitError{Code: ExitUsage, Err: err}
		}
		return nil, &ExitError{Code: ExitUsage, Err: err}
	}
	return cfg, nil
}

// ensureRunDir creates .raceproof next to the config, with its own
// .gitignore.
func ensureRunDir(cfg *config.Config) (string, error) {
	dir := filepath.Join(cfg.Dir, runDirName)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", &ExitError{Code: ExitEnv, Err: err}
	}
	gi := filepath.Join(dir, ".gitignore")
	if _, err := os.Stat(gi); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(gi, []byte("*\n"), 0o600); err != nil {
			return "", &ExitError{Code: ExitEnv, Err: err}
		}
	}
	return dir, nil
}

// newLogger logs to stderr: debug with -v, warnings otherwise.
func newLogger(w io.Writer, verbose bool) *slog.Logger {
	level := slog.LevelWarn
	if verbose {
		level = slog.LevelDebug
	}
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: level}))
}

// signalContext is cancelled on SIGINT or SIGTERM. Every command that starts
// the app stops it on the way out, whatever the path (AC2.3).
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// sessionErr maps an error from a session to an exit code.
func sessionErr(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return &ExitError{Code: ExitEnv, Err: errors.New("interrupted; the app was stopped and the database restored")}
	}
	var ee *ExitError
	if errors.As(err, &ee) {
		return err
	}
	var env *explore.EnvError
	if errors.As(err, &env) {
		return &ExitError{Code: ExitEnv, Err: err}
	}
	return &ExitError{Code: ExitInternal, Err: err}
}

// commonFlags are shared by check, trace and replay.
type commonFlags struct {
	config        string
	endpoints     multiFlag
	showValues    bool
	verbose       bool
	allowRemoteDB bool
	maxRows       int
}

func (c *commonFlags) register(fs *flag.FlagSet, withEndpoints bool) {
	fs.StringVar(&c.config, "config", "raceproof.toml", "config file")
	fs.BoolVar(&c.showValues, "show-values", false, "show SQL literal values instead of ?")
	if withEndpoints {
		fs.Var(&c.endpoints, "endpoint", "only this endpoint (repeatable)")
		fs.BoolVar(&c.verbose, "v", false, "print progress, noise statements and hold events to stderr")
	}
}

// selectEndpoints narrows the config to the endpoints named with --endpoint.
func selectEndpoints(cfg *config.Config, names []string) error {
	if len(names) == 0 {
		return nil
	}
	var out []config.Endpoint
	for _, n := range names {
		ep, ok := cfg.Endpoint(n)
		if !ok {
			return usageErr("no endpoint named %q in %s", n, cfg.Path)
		}
		out = append(out, ep)
	}
	cfg.Endpoints = out
	return nil
}

// openSession opens a session, printing the truncation notice to stderr.
func openSession(ctx context.Context, e *env, cfg *config.Config, cf *commonFlags, log *slog.Logger) (*explore.Session, error) {
	runDir, err := ensureRunDir(cfg)
	if err != nil {
		return nil, err
	}
	s, err := explore.Open(ctx, cfg, explore.Options{
		AllowRemoteDB: cf.allowRemoteDB,
		MaxRows:       cf.maxRows,
		RunDir:        runDir,
		Notice:        func(n string) { fmt.Fprintln(e.stderr, n) },
		Log:           log,
		Timing:        testTiming,
	})
	if err != nil {
		return nil, sessionErr(ctx, err)
	}
	return s, nil
}

// testTiming lets tests shorten the idle window.
var testTiming *explore.Timing
