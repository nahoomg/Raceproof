package pgtemp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// DefaultTestURL is the server `make db` starts.
const DefaultTestURL = //nolint:gosec // the throwaway test server's well-known password
"postgres://postgres:postgres@127.0.0.1:55432/postgres?sslmode=disable"

var (
	probeOnce sync.Once
	probeOK   bool
)

// ForTest returns a superuser URL for a fresh database on a disposable server
// and drops the database when the test ends. The server is
// RACEPROOF_TEST_DATABASE_URL when set, else the one `make db` runs on port
// 55432, else a temporary cluster. With RACEPROOF_REQUIRE_DB=1, a missing
// server fails the test instead of skipping it.
func ForTest(t testing.TB) string {
	t.Helper()
	server := serverURL(t)
	return CreateDatabase(t, server)
}

// serverURL picks the disposable server for ForTest.
func serverURL(t testing.TB) string {
	t.Helper()
	if u := os.Getenv("RACEPROOF_TEST_DATABASE_URL"); u != "" {
		return u
	}
	probeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		conn, err := pgx.Connect(ctx, DefaultTestURL)
		if err == nil {
			probeOK = true
			_ = conn.Close(ctx)
		}
	})
	if probeOK {
		return DefaultTestURL
	}
	if os.Geteuid() == 0 {
		missing(t, "no test database: set RACEPROOF_TEST_DATABASE_URL or run `make db` (initdb refuses to run as root)")
	}
	if _, err := FindBinaries(); err != nil {
		missing(t, "no test database: set RACEPROOF_TEST_DATABASE_URL, run `make db`, or put initdb on PATH")
	}
	return Temporary(t)
}

func missing(t testing.TB, msg string) {
	t.Helper()
	if os.Getenv("RACEPROOF_REQUIRE_DB") == "1" {
		t.Fatal(msg)
	}
	t.Skip(msg)
}

// CreateDatabase creates a uniquely named database on the server at
// serverURL, returns its URL, and drops it when the test ends.
func CreateDatabase(t testing.TB, serverURL string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, serverURL)
	if err != nil {
		missing(t, "test database unreachable: "+err.Error())
	}
	defer conn.Close(ctx)
	name := "rp_test_" + randomHex(6)
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		conn, err := pgx.Connect(ctx, serverURL)
		if err != nil {
			t.Errorf("drop database %s: %v", name, err)
			return
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop database %s: %v", name, err)
		}
	})
	return WithDatabase(serverURL, name)
}

// WithDatabase returns serverURL with its database replaced by name.
func WithDatabase(serverURL, name string) string {
	u, err := url.Parse(serverURL)
	if err != nil {
		return serverURL
	}
	u.Path = "/" + name
	return u.String()
}

// Temporary starts a throwaway cluster with trust authentication for this
// test and returns a superuser URL for its postgres database. It skips when
// initdb isn't available or the test runs as root, unless
// RACEPROOF_REQUIRE_TEMP_CLUSTER=1, which fails instead.
func Temporary(t testing.TB) string {
	t.Helper()
	c, err := Start(context.Background())
	if err != nil {
		if os.Getenv("RACEPROOF_REQUIRE_TEMP_CLUSTER") == "1" {
			t.Fatalf("temporary cluster: %v", err)
		}
		t.Skipf("temporary cluster unavailable: %v", err)
	}
	t.Cleanup(func() {
		if err := c.Stop(); err != nil {
			t.Errorf("stop temporary cluster: %v", err)
		}
	})
	return c.URL
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
