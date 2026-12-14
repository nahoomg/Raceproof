// Package explore runs raceproof's experiments: it calibrates noise, records
// each endpoint's solo trace, runs the one-at-a-time orders and the forced
// interleavings, and assigns results and verdicts.
package explore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nahoomg/raceproof/internal/app"
	"github.com/nahoomg/raceproof/internal/config"
	"github.com/nahoomg/raceproof/internal/dbstate"
	"github.com/nahoomg/raceproof/internal/wire"
)

// Options are the command-line settings a session needs.
type Options struct {
	AllowRemoteDB bool
	MaxRows       int
	RunDir        string       // .raceproof, for app.log
	Notice        func(string) // prints the AC9.4 notice; called before the first reset
	Log           *slog.Logger // progress and diagnostics
	Env           []string     // base environment for the app; default os.Environ()
	Timing        *Timing      // test overrides
}

// Timing holds the experiment's time constants (SPEC §11 decision 3).
type Timing struct {
	IdleWindow    time.Duration // noise calibration
	Quiet         time.Duration // no new events for this long means done
	MaxQuiet      time.Duration
	LockPoll      time.Duration
	LockThreshold time.Duration
}

// DefaultTiming is SPEC §6's.
func DefaultTiming() Timing {
	return Timing{
		IdleWindow:    2 * time.Second,
		Quiet:         50 * time.Millisecond,
		MaxQuiet:      time.Second,
		LockPoll:      10 * time.Millisecond,
		LockThreshold: 50 * time.Millisecond,
	}
}

// Session is everything one run needs: the admin connection, the proxy and
// the running app.
type Session struct {
	Config *config.Config
	Admin  *dbstate.Admin
	Proxy  *wire.Proxy
	App    *app.Manager
	Client *app.Client
	Timing Timing
	Log    *slog.Logger

	env      []string
	served   chan error
	closed   bool
	snapshot bool
	touched  bool // a reset ran, so Close restores the baseline
	noise    map[string]bool
}

// EnvError is an environment problem (exit 3).
type EnvError struct{ Err error }

func (e *EnvError) Error() string { return e.Err.Error() }
func (e *EnvError) Unwrap() error { return e.Err }

func envErr(format string, a ...any) error { return &EnvError{Err: fmt.Errorf(format, a...)} }

// Upstream returns the network and address of the server in a database URL,
// for the proxy to dial.
func Upstream(dbURL string) (network, addr string, err error) {
	cfg, err := pgconn.ParseConfig(dbURL)
	if err != nil {
		return "", "", err
	}
	if strings.HasPrefix(cfg.Host, "/") {
		return "unix", filepath.Join(cfg.Host, ".s.PGSQL."+strconv.Itoa(int(cfg.Port))), nil
	}
	return "tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(int(cfg.Port))), nil
}

// Open applies the guards, takes the baseline, starts the proxy and starts
// the app, waiting until it's ready. On error, everything started is stopped.
func Open(ctx context.Context, cfg *config.Config, opts Options) (s *Session, err error) {
	log := opts.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	timing := DefaultTiming()
	if opts.Timing != nil {
		timing = *opts.Timing
	}
	sess := &Session{Config: cfg, Timing: timing, Log: log, snapshot: cfg.Database.Reset == "snapshot"}
	s = sess
	defer func() {
		// The returns below set s to nil, so close through sess.
		if err != nil {
			sess.Close()
			s = nil
		}
	}()

	admin, err := dbstate.Open(ctx, dbstate.Options{
		URL:              cfg.Database.URL,
		Schemas:          cfg.Database.Schemas,
		IgnoreTables:     cfg.Compare.IgnoreTables,
		IgnoreColumns:    cfg.Compare.IgnoreColumns,
		ExactIDs:         cfg.Compare.ExactIDs,
		AllowRemote:      opts.AllowRemoteDB,
		RequireSuperuser: s.snapshot,
		MaxRows:          opts.MaxRows,
	})
	if err != nil {
		return nil, &EnvError{Err: err}
	}
	s.Admin = admin
	if err := admin.Introspect(ctx); err != nil {
		return nil, envErr("introspect %s: %w", dbstate.Redact(cfg.Database.URL), err)
	}
	notice, err := admin.Baseline(ctx)
	if err != nil {
		return nil, &EnvError{Err: err}
	}
	if !s.snapshot {
		name, host := admin.Database()
		notice = fmt.Sprintf("raceproof will run database.reset_command between runs, and compare %d tables in database %q on %s", len(admin.Tables()), name, host)
	}
	if opts.Notice != nil {
		opts.Notice(notice)
	}

	network, addr, err := Upstream(cfg.Database.URL)
	if err != nil {
		return nil, envErr("database.url: %w", err)
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", cfg.Proxy.Listen)
	if err != nil {
		return nil, envErr("the proxy can't listen on %s (is the port in use, or a stale app still running?): %w", cfg.Proxy.Listen, err)
	}
	s.Proxy = wire.New(network, addr, log)
	s.served = make(chan error, 1)
	proxy, served := s.Proxy, s.served
	go func() { served <- proxy.Serve(ln) }()

	base := opts.Env
	if base == nil {
		base = os.Environ()
	}
	env := append(append([]string{}, base...), "RACEPROOF_PROXY_ADDR="+cfg.Proxy.Listen)
	for _, k := range sortedKeys(cfg.App.Env) {
		env = append(env, k+"="+cfg.App.Env[k])
	}
	s.env = env
	if opts.RunDir != "" {
		if err := os.MkdirAll(opts.RunDir, 0o750); err != nil {
			return nil, &EnvError{Err: err}
		}
	}
	s.App = &app.Manager{
		Command:      cfg.App.Command,
		Dir:          cfg.AppDir(),
		Env:          env,
		LogPath:      filepath.Join(opts.RunDir, "app.log"),
		ReadyURL:     cfg.App.ReadyURL,
		ReadyTimeout: cfg.App.ReadyTimeout.Duration,
		Log:          log,
	}
	// Start from the baseline, so the app sees the same data on every run.
	s.touched = true
	if err := s.Reset(ctx); err != nil {
		return nil, err
	}
	if err := s.App.Start(ctx); err != nil {
		return nil, &EnvError{Err: err}
	}
	if err := s.App.WaitReady(ctx); err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, err
		}
		return nil, &EnvError{Err: err}
	}
	s.Client = app.NewClient(cfg.App.BaseURL, cfg.App.RequestTimeout.Duration)
	log.Debug("session ready", "proxy", cfg.Proxy.Listen, "upstream", addr)
	return s, nil
}

// Reset restores the database: the snapshot reset, or reset_command.
func (s *Session) Reset(ctx context.Context) error {
	if s.snapshot {
		if err := s.Admin.Reset(ctx); err != nil {
			return &EnvError{Err: err}
		}
		return nil
	}
	if err := app.RunCommand(ctx, s.Config.Database.ResetCommand, s.Config.Dir, s.envOrDefault(), 60*time.Second); err != nil {
		return &EnvError{Err: err}
	}
	return nil
}

func (s *Session) envOrDefault() []string {
	if s.env != nil {
		return s.env
	}
	return os.Environ()
}

// Close stops the app's process group, closes the proxy, restores the
// baseline and closes the admin connection. It's safe to call twice.
func (s *Session) Close() {
	if s == nil || s.closed {
		return
	}
	s.closed = true
	if s.App != nil {
		if err := s.App.Stop(); err != nil {
			s.Log.Warn("stop app", "err", err)
		}
	}
	if s.Client != nil {
		s.Client.CloseIdle()
	}
	if s.Proxy != nil {
		_ = s.Proxy.Close()
		if err := <-s.served; err != nil {
			s.Log.Warn("proxy", "err", err)
		}
	}
	if s.Admin != nil {
		if s.touched {
			ctx, cancel := context.WithTimeout(context.Background(), 70*time.Second)
			if err := s.Reset(ctx); err != nil {
				s.Log.Warn("final reset", "err", err)
			}
			cancel()
		}
		_ = s.Admin.Close()
	}
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}
