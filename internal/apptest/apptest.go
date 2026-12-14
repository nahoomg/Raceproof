//go:build !windows

// Package apptest helps tests that start apps: NoOrphans checks that no
// process outlives a test, and Run turns the test binary into one of a few
// small apps when the environment asks for one.
package apptest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nahoomg/raceproof/internal/app"
	"github.com/nahoomg/raceproof/internal/testbed"
)

// NoOrphans records the process groups that app starts during the test, and
// fails the test at cleanup if any process in them is still alive.
func NoOrphans(t testing.TB) {
	t.Helper()
	var mu sync.Mutex
	var groups []int
	remove := app.AddStartHook(func(pgid int) {
		mu.Lock()
		groups = append(groups, pgid)
		mu.Unlock()
	})
	t.Cleanup(func() {
		remove()
		mu.Lock()
		defer mu.Unlock()
		for _, g := range groups {
			// Give a just-stopped group a moment to finish exiting.
			deadline := time.Now().Add(2 * time.Second)
			alive := app.GroupAlive(g)
			for len(alive) > 0 && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
				alive = app.GroupAlive(g)
			}
			if len(alive) > 0 {
				t.Errorf("orphaned processes %v of process group %d are still alive", alive, g)
				_ = syscall.Kill(-g, syscall.SIGKILL)
			}
		}
	})
}

// Environment variables that select an app.
const (
	EnvTestbedAddr = "RACEPROOF_TESTBED_ADDR"
	EnvTestbedDSN  = "RACEPROOF_TESTBED_DSN"
	EnvApp         = "RACEPROOF_TESTAPP"
	EnvAddr        = "RACEPROOF_TESTAPP_ADDR"
	EnvDSN         = "RACEPROOF_TESTAPP_DSN"
)

// Run runs the app the environment selects and exits; it returns false when
// none is selected. Call it first thing in TestMain.
func Run() bool {
	if addr := os.Getenv(EnvTestbedAddr); addr != "" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		err := testbed.Serve(ctx, addr, os.Getenv(EnvTestbedDSN))
		stop()
		exit(err)
		return true
	}
	mode := os.Getenv(EnvApp)
	if mode == "" {
		return false
	}
	var err error
	switch mode {
	case "ignore-term":
		err = ignoreTerm()
	case "sleeper":
		signal.Ignore(syscall.SIGTERM)
		time.Sleep(time.Hour)
	case "exit-early":
		for i := 1; i <= 30; i++ {
			fmt.Printf("log line %d\n", i)
		}
		fmt.Fprintln(os.Stderr, "fatal: config is broken")
		os.Exit(3)
	case "never-ready":
		for i := 1; i <= 25; i++ {
			fmt.Printf("starting %d\n", i)
		}
		err = serve(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
	case "poller":
		err = poller()
	case "flaky":
		err = flaky(false)
	case "diverge":
		err = flaky(true)
	default:
		err = fmt.Errorf("unknown %s %q", EnvApp, mode)
	}
	exit(err)
	return true
}

func exit(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

// serve serves h on $RACEPROOF_TESTAPP_ADDR until SIGTERM or SIGINT.
func serve(h http.Handler) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serveCtx(ctx, h)
}

func serveCtx(ctx context.Context, h http.Handler) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", os.Getenv(EnvAddr))
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func healthz(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
}

// ignoreTerm ignores SIGTERM, starts a child that does too, and serves
// /healthz forever.
func ignoreTerm() error {
	signal.Ignore(syscall.SIGTERM)
	self, err := os.Executable()
	if err != nil {
		return err
	}
	child := exec.Command(self) //nolint:noctx // the child lives as long as the group
	child.Env = append(os.Environ(), EnvApp+"=sleeper")
	if err := child.Start(); err != nil {
		return err
	}
	fmt.Printf("child %d\n", child.Process.Pid)
	mux := http.NewServeMux()
	healthz(mux)
	return serveCtx(context.Background(), mux)
}

// poller polls the database every 200 ms and runs an INSERT on POST /do.
func poller() error {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv(EnvDSN))
	if err != nil {
		return err
	}
	defer pool.Close()
	go func() {
		for {
			_, _ = pool.Exec(ctx, "SELECT 1 AS job_poll")
			time.Sleep(200 * time.Millisecond)
		}
	}()
	mux := http.NewServeMux()
	healthz(mux)
	mux.HandleFunc("POST /do", func(w http.ResponseWriter, r *http.Request) {
		if _, err := pool.Exec(r.Context(), "INSERT INTO items (name) VALUES ($1)", "x"); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST /nothing", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("POST /fail", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", http.StatusInternalServerError) })
	mux.HandleFunc("POST /slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(5 * time.Second):
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusOK)
	})
	return serve(mux)
}

// EnvFlakyExtra lists the request numbers (counted from 1) on which the
// flaky app inserts a second, duplicate row.
const EnvFlakyExtra = "RACEPROOF_FLAKY_EXTRA"

// flaky counts rows and inserts one, in a transaction, plus a duplicate row
// on the request numbers EnvFlakyExtra lists: its result depends on which
// run it is, not on how the requests interleave. With "diverge" set, from
// request 6 on it runs a different statement after begin.
func flaky(diverge bool) error {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv(EnvDSN))
	if err != nil {
		return err
	}
	defer pool.Close()
	extra := map[int64]bool{}
	for _, f := range strings.Split(os.Getenv(EnvFlakyExtra), ",") {
		var n int64
		if _, err := fmt.Sscan(f, &n); err == nil {
			extra[n] = true
		}
	}
	var count atomic.Int64
	mux := http.NewServeMux()
	healthz(mux)
	mux.HandleFunc("POST /flaky", func(w http.ResponseWriter, r *http.Request) {
		n := count.Add(1)
		tx, err := pool.Begin(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer func() { _ = tx.Rollback(r.Context()) }()
		check := "SELECT count(*) FROM items"
		if diverge && n >= 6 {
			check = "SELECT count(*) + 0 FROM items"
		}
		var c int
		if err := tx.QueryRow(r.Context(), check).Scan(&c); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		rows := 1
		if extra[n] {
			rows = 2
		}
		for range rows {
			if _, err := tx.Exec(r.Context(), "INSERT INTO items (name) VALUES ($1)", "x"); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		if err := tx.Commit(r.Context()); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return serve(mux)
}

// Env returns os.Environ with the given KEY=VALUE pairs added.
func Env(pairs ...string) []string {
	return append(os.Environ(), pairs...)
}

// FreeAddr returns a free 127.0.0.1 address.
func FreeAddr(t testing.TB) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// Quote formats a list of strings as a TOML array.
func Quote(args ...string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = fmt.Sprintf("%q", a)
	}
	return "[" + strings.Join(q, ", ") + "]"
}
