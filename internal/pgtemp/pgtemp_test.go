package pgtemp

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestPgtempForTestCreatesAndDrops(t *testing.T) {
	server := serverURL(t)
	var dbName string
	t.Run("inner", func(t *testing.T) {
		dsn := CreateDatabase(t, server)
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		if err := conn.QueryRow(ctx, "SELECT current_database()").Scan(&dbName); err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(dsn)
		if want := strings.TrimPrefix(u.Path, "/"); dbName != want || !strings.HasPrefix(dbName, "rp_test_") {
			t.Fatalf("connected to %q, URL names %q", dbName, want)
		}
		var super bool
		if err := conn.QueryRow(ctx, "SELECT rolsuper FROM pg_roles WHERE rolname = current_user").Scan(&super); err != nil || !super {
			t.Fatalf("not a superuser (%v)", err)
		}
	})
	if dbName == "" {
		t.Fatal("inner test didn't run")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var n int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM pg_database WHERE datname = $1", dbName).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("database %s still exists after the test", dbName)
	}
}

func TestWithDatabase(t *testing.T) {
	got := WithDatabase("postgres://u@127.0.0.1:5432/postgres?sslmode=disable", "x")
	if got != "postgres://u@127.0.0.1:5432/x?sslmode=disable" {
		t.Fatal(got)
	}
}
