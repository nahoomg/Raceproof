package pgtemp

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// NewDatabase creates the database prefix_<8 hex digits> on the disposable
// server at serverURL, runs schema in it, and returns its URL and a function
// that drops it.
func NewDatabase(ctx context.Context, serverURL, prefix, schema string) (dbURL string, drop func(context.Context) error, err error) {
	conn, err := pgx.Connect(ctx, serverURL)
	if err != nil {
		return "", nil, err
	}
	defer conn.Close(ctx)
	name := prefix + "_" + randomHex(4)
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		return "", nil, fmt.Errorf("create database %s: %w", name, err)
	}
	drop = func(ctx context.Context) error {
		conn, err := pgx.Connect(ctx, serverURL)
		if err != nil {
			return err
		}
		defer conn.Close(ctx)
		_, err = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		return err
	}
	dbURL = WithDatabase(serverURL, name)
	if schema != "" {
		db, err := pgx.Connect(ctx, dbURL)
		if err != nil {
			_ = drop(ctx)
			return "", nil, err
		}
		defer db.Close(ctx)
		if _, err := db.Exec(ctx, schema); err != nil {
			_ = drop(ctx)
			return "", nil, fmt.Errorf("load schema: %w", err)
		}
	}
	return dbURL, drop, nil
}
