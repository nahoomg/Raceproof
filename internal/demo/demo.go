// Package demo runs raceproof against the testbed shop (SPEC §4.7): it gets
// a Postgres server, creates a database with the shop's schema, runs check
// on the seven endpoints, and compares the results with §12.2.
package demo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strings"

	"github.com/nahoomg/raceproof/internal/config"
	"github.com/nahoomg/raceproof/internal/dbstate"
	"github.com/nahoomg/raceproof/internal/explore"
	"github.com/nahoomg/raceproof/internal/pgtemp"
	"github.com/nahoomg/raceproof/internal/testbed"
)

// ErrNoServer means no --db was given and no temporary cluster could be
// started (no binaries, or running as root).
var ErrNoServer = errors.New("no Postgres server for the demo")

// NoServerHelp is printed with ErrNoServer (§4.7). The password is the
// throwaway container's.
/* #nosec G101 -- the documented password of a throwaway container */
const NoServerHelp = `raceproof demo needs Postgres 16 or later. Start a throwaway one with Docker:
  docker run --rm -d --name raceproof-demo -p 55432:5432 -e POSTGRES_PASSWORD=postgres postgres:19
then run:
  raceproof demo --db postgres://postgres:postgres@127.0.0.1:55432/postgres`

// Endpoints are the seven endpoints of §12.1, in order.
var Endpoints = []struct{ Name, Path string }{
	{"redeem-naive", "/redeem/naive?code=GIFT50&amount=5000"},
	{"redeem-naive-simple", "/redeem/naive-simple?code=GIFT50&amount=5000"},
	{"redeem-locked", "/redeem/locked?code=GIFT50&amount=5000"},
	{"redeem-atomic", "/redeem/atomic?code=GIFT50&amount=5000"},
	{"redeem-autocommit", "/redeem/autocommit?code=GIFT50&amount=5000"},
	{"signup-naive", "/signup/naive?email=sam@example.com"},
	{"signup-unique", "/signup/unique?email=sam@example.com"},
}

// Expected is §12.2: per endpoint, the verdict, then one entry per hold
// point: "result status1 status2", with " waited" after a lock wait.
var Expected = map[string][]string{
	"redeem-naive":        {"race", "same 409 200", "race 200 200", "race 200 200 waited", "race 200 200 waited"},
	"redeem-naive-simple": {"race", "same 409 200", "race 200 200", "race 200 200 waited", "race 200 200 waited"},
	"redeem-locked":       {"no-race-found", "same 409 200", "same 200 409 waited", "same 200 409 waited", "same 200 409 waited"},
	"redeem-atomic":       {"no-race-found", "same 409 200", "same 200 409 waited", "same 200 409 waited"},
	"redeem-autocommit":   {"race", "race 200 200", "same 200 409"},
	"signup-naive":        {"race", "same 409 200", "race 200 200", "race 200 200"},
	"signup-unique":       {"no-race-found", "same 409 200", "same 409 200", "same 200 409 waited"},
}

// Options configure a demo run.
type Options struct {
	DB       string              // a superuser URL on a loopback server; empty starts a temporary cluster
	Keep     bool                // keep the database and the temporary cluster
	Exe      string              // the raceproof binary, re-executed as the shop
	Expected map[string][]string // defaults to Expected
	Log      *slog.Logger
	Timing   *explore.Timing
}

// Result is a finished demo.
type Result struct {
	Run        *explore.Run
	Mismatches []string // empty when the run matched the expectation
	Kept       string   // where the database and cluster are, with --keep
}

// Run runs the demo. The shop, and unless Keep the database and the
// temporary cluster, are gone when it returns, on every path.
func Run(ctx context.Context, opts Options) (res *Result, err error) {
	log := opts.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	server := opts.DB
	var cluster *pgtemp.Cluster
	if server == "" {
		cluster, err = pgtemp.Start(ctx)
		if errors.Is(err, pgtemp.ErrRoot) || errors.Is(err, pgtemp.ErrNoBinaries) {
			return nil, fmt.Errorf("%w: %w", ErrNoServer, err)
		}
		if err != nil {
			return nil, &explore.EnvError{Err: err}
		}
		server = cluster.URL
		defer func() {
			if !opts.Keep {
				if stopErr := cluster.Stop(); stopErr != nil && err == nil {
					err = &explore.EnvError{Err: stopErr}
				}
			}
		}()
	}
	dbURL, drop, err := pgtemp.NewDatabase(ctx, server, "raceproof_demo", testbed.Schema)
	if err != nil {
		return nil, &explore.EnvError{Err: fmt.Errorf("demo database: %w", err)}
	}
	defer func() {
		if !opts.Keep {
			if dropErr := drop(context.WithoutCancel(ctx)); dropErr != nil && err == nil {
				err = &explore.EnvError{Err: dropErr}
			}
		}
	}()
	runDir, err := os.MkdirTemp("", "raceproof-demo-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(runDir)

	cfg, err := Config(dbURL, opts.Exe)
	if err != nil {
		return nil, err
	}
	s, err := explore.Open(ctx, cfg, explore.Options{RunDir: runDir, Log: log, Timing: opts.Timing})
	if err != nil {
		return nil, err
	}
	run, err := s.Check(ctx, cfg.Endpoints, explore.Check{Confirm: 2})
	s.Close()
	if err != nil {
		return nil, err
	}
	expected := opts.Expected
	if expected == nil {
		expected = Expected
	}
	res = &Result{Run: run, Mismatches: Compare(run, expected)}
	if opts.Keep {
		res.Kept = "the demo database is " + dbstate.Redact(dbURL)
		if cluster != nil {
			res.Kept += fmt.Sprintf(", on a temporary cluster in %s (stop it with: pg_ctl -D %s/data stop)", cluster.Dir, cluster.Dir)
		}
	}
	return res, nil
}

// Config is the check configuration for the shop: the shop is the raceproof
// binary exe, re-executed as "raceproof __testbed".
func Config(dbURL, exe string) (*config.Config, error) {
	appAddr, err := freeAddr()
	if err != nil {
		return nil, err
	}
	proxyAddr, err := freeAddr()
	if err != nil {
		return nil, err
	}
	shopDSN := strings.Replace(dbURL, hostPort(dbURL), "${RACEPROOF_PROXY_ADDR}", 1)
	if strings.Contains(shopDSN, "?") {
		shopDSN += "&client_encoding=UTF8"
	} else {
		shopDSN += "?client_encoding=UTF8"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "version = 1\n[database]\nurl = %q\n[proxy]\nlisten = %q\n", dbURL, proxyAddr)
	fmt.Fprintf(&b, "[app]\ncommand = [%q, \"__testbed\", \"--addr\", %q]\n", exe, appAddr)
	fmt.Fprintf(&b, "ready_url = \"http://%s/healthz\"\nbase_url = \"http://%s\"\n", appAddr, appAddr)
	// RACEPROOF_TESTBED_ADDR lets a test binary standing in for raceproof
	// serve the shop too.
	fmt.Fprintf(&b, "[app.env]\nRACEPROOF_TESTBED_DSN = %q\nRACEPROOF_TESTBED_ADDR = %q\n", shopDSN, appAddr)
	for _, e := range Endpoints {
		fmt.Fprintf(&b, "[[endpoint]]\nname = %q\npath = %q\n", e.Name, e.Path)
	}
	return config.Parse(b.String(), os.TempDir(), "demo", func(string) (string, bool) { return "", false })
}

func hostPort(u string) string {
	rest := u[strings.Index(u, "://")+3:]
	if at := strings.Index(rest, "@"); at >= 0 {
		rest = rest[at+1:]
	}
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		rest = rest[:i]
	}
	return rest
}

func freeAddr() (string, error) {
	port, err := pgtemp.FreePort()
	if err != nil {
		return "", err
	}
	return net.JoinHostPort("127.0.0.1", fmt.Sprint(port)), nil
}

// Compare lists how a run differs from the expectation, hold point by hold
// point. It returns nil when they match.
func Compare(run *explore.Run, expected map[string][]string) []string {
	var out []string
	seen := map[string]bool{}
	for _, ep := range run.Endpoints {
		seen[ep.Name] = true
		want, ok := expected[ep.Name]
		if !ok {
			out = append(out, ep.Name+": not expected")
			continue
		}
		got := []string{ep.Verdict}
		for _, il := range ep.Interleavings {
			s := fmt.Sprintf("%s %d %d", il.Result, il.Statuses[0], il.Statuses[1])
			if il.WaitedForLock {
				s += " waited"
			}
			got = append(got, s)
		}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			out = append(out, fmt.Sprintf("%s: got %q, want %q", ep.Name, got, want))
		}
	}
	for _, e := range Endpoints {
		if _, ok := expected[e.Name]; ok && !seen[e.Name] {
			out = append(out, e.Name+": missing")
		}
	}
	return out
}
