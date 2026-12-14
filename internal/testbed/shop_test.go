package testbed

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nahoomg/raceproof/internal/pgtemp"
)

// Endpoints lists the shop's seven endpoints in the order of SPEC §12.1.
var endpoints = []struct{ name, path string }{
	{"redeem-naive", "/redeem/naive?code=GIFT50&amount=5000"},
	{"redeem-naive-simple", "/redeem/naive-simple?code=GIFT50&amount=5000"},
	{"redeem-locked", "/redeem/locked?code=GIFT50&amount=5000"},
	{"redeem-atomic", "/redeem/atomic?code=GIFT50&amount=5000"},
	{"redeem-autocommit", "/redeem/autocommit?code=GIFT50&amount=5000"},
	{"signup-naive", "/signup/naive?email=sam@example.com"},
	{"signup-unique", "/signup/unique?email=sam@example.com"},
}

// TestTestbedOneAtATime proves the premise of the demo: one request at a
// time, every endpoint behaves correctly (200, then 409).
func TestTestbedOneAtATime(t *testing.T) {
	dsn := pgtemp.ForTest(t) + "&client_encoding=UTF8"
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	srv := httptest.NewServer(Handler(pool))
	defer srv.Close()

	for _, ep := range endpoints {
		t.Run(ep.name, func(t *testing.T) {
			if _, err := pool.Exec(ctx, "DROP SCHEMA public CASCADE; CREATE SCHEMA public;"); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, Schema); err != nil {
				t.Fatal(err)
			}
			for i, want := range []int{http.StatusOK, http.StatusConflict} {
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+ep.path, http.NoBody)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := srv.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != want {
					t.Fatalf("request %d: status %d, want %d", i+1, resp.StatusCode, want)
				}
			}
		})
	}
}
