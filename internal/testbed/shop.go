// Package testbed is the demo shop: one gift card, and endpoints that redeem
// it or sign up a user, some written with a race and some without.
package testbed

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Schema creates the shop's tables and its one gift card.
//
//go:embed schema.sql
var Schema string

const selectBalance = "SELECT balance_cents FROM gift_cards WHERE code = $1"

// Handler serves the shop's endpoints on pool.
func Handler(pool *pgxpool.Pool) http.Handler {
	s := &shop{pool: pool}
	cached, simple := pgx.QueryExecModeCacheStatement, pgx.QueryExecModeSimpleProtocol
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("POST /redeem/naive", s.redeem(selectBalance, cached))
	mux.HandleFunc("POST /redeem/naive-simple", s.redeem(selectBalance, simple))
	mux.HandleFunc("POST /redeem/locked", s.redeem(selectBalance+" FOR UPDATE", cached))
	mux.HandleFunc("POST /redeem/atomic", s.redeemAtomic)
	mux.HandleFunc("POST /redeem/autocommit", s.redeemAutocommit)
	mux.HandleFunc("POST /signup/naive", s.signup("users", false))
	mux.HandleFunc("POST /signup/unique", s.signup("users_unique", true))
	return mux
}

// Serve runs the shop on addr until ctx ends. The hidden `raceproof __testbed`
// subcommand calls it, so the demo needs no second binary.
func Serve(ctx context.Context, addr, dsn string) error {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	ln, err := net.Listen("tcp", addr) //nolint:noctx // the shop listens for its whole life; ctx ends it through Shutdown
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: Handler(pool), ReadHeaderTimeout: 5 * time.Second}
	go func() { //nolint:gosec // Shutdown needs a fresh context: ctx has already ended
		<-ctx.Done()
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(stop)
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

type shop struct{ pool *pgxpool.Pool }

func params(r *http.Request) (string, int) {
	amount, _ := strconv.Atoi(r.URL.Query().Get("amount"))
	return r.URL.Query().Get("code"), amount
}

// redeem reads the balance, checks it, and writes a new balance computed in
// Go. Without FOR UPDATE, two requests can both read the old balance.
func (s *shop) redeem(readSQL string, mode pgx.QueryExecMode) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		code, amount := params(r)
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var balance int
		if err := tx.QueryRow(ctx, readSQL, mode, code).Scan(&balance); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if balance < amount {
			http.Error(w, "insufficient balance", http.StatusConflict)
			return
		}
		if _, err := tx.Exec(ctx, "UPDATE gift_cards SET balance_cents = $1 WHERE code = $2", mode, balance-amount, code); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if _, err := tx.Exec(ctx, "INSERT INTO orders (card_code, amount_cents) VALUES ($1, $2)", mode, code, amount); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		fmt.Fprintln(w, "ok")
	}
}

// redeemAtomic checks and updates in one statement, so the row lock decides.
func (s *shop) redeemAtomic(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	code, amount := params(r)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, "UPDATE gift_cards SET balance_cents = balance_cents - $1 WHERE code = $2 AND balance_cents >= $1", amount, code)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if tag.RowsAffected() == 0 {
		http.Error(w, "insufficient balance", http.StatusConflict)
		return
	}
	if _, err := tx.Exec(ctx, "INSERT INTO orders (card_code, amount_cents) VALUES ($1, $2)", code, amount); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	fmt.Fprintln(w, "ok")
}

// redeemAutocommit runs the naive steps without a transaction.
func (s *shop) redeemAutocommit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	code, amount := params(r)
	var balance int
	if err := s.pool.QueryRow(ctx, selectBalance, code).Scan(&balance); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if balance < amount {
		http.Error(w, "insufficient balance", http.StatusConflict)
		return
	}
	if _, err := s.pool.Exec(ctx, "UPDATE gift_cards SET balance_cents = $1 WHERE code = $2", balance-amount, code); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if _, err := s.pool.Exec(ctx, "INSERT INTO orders (card_code, amount_cents) VALUES ($1, $2)", code, amount); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	fmt.Fprintln(w, "ok")
}

// signup checks that the email is free, then inserts it. Only users_unique
// has a UNIQUE constraint behind the check.
func (s *shop) signup(table string, mapUnique bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		email := r.URL.Query().Get("email")
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE email = $1" /* #nosec G202 -- table is a constant */, email).Scan(&n); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if n > 0 {
			http.Error(w, "email taken", http.StatusConflict)
			return
		}
		if _, err := tx.Exec(ctx, "INSERT INTO "+table+" (email) VALUES ($1)", email); err != nil {
			var pgErr *pgconn.PgError
			if mapUnique && errors.As(err, &pgErr) && pgErr.Code == "23505" {
				http.Error(w, "email taken", http.StatusConflict)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		fmt.Fprintln(w, "ok")
	}
}
