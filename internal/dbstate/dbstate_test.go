package dbstate

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nahoomg/raceproof/internal/pgtemp"
)

//go:embed testdata/schema.sql
var testSchema string

// setup creates a fresh database with the AC4.2 schema and returns its URL
// and a direct connection for the test's own SQL.
func setup(t *testing.T) (string, *pgx.Conn) {
	t.Helper()
	dsn := pgtemp.ForTest(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, testSchema); err != nil {
		t.Fatal(err)
	}
	return dsn, conn
}

func open(t *testing.T, opts Options) *Admin {
	t.Helper()
	a, err := Open(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	if err := a.Introspect(context.Background()); err != nil {
		t.Fatal(err)
	}
	return a
}

func exec(t *testing.T, c *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := c.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func TestAC4_1_Introspection(t *testing.T) {
	dsn, _ := setup(t)
	a := open(t, Options{URL: dsn, RequireSuperuser: true})
	type tbl struct {
		Columns   []string
		Surrogate []bool
		PK        []string
		Partition bool
	}
	got := map[string]tbl{}
	var names []string
	for _, x := range a.Tables() {
		names = append(names, x.Name)
		got[x.Name] = tbl{x.Columns, x.Surrogate, x.PrimaryKey, x.Partition}
	}
	if want := []string{"public.audit_log", "public.authors", "public.books", "public.events"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("tables %v, want %v (partitions are covered through their parent)", names, want)
	}
	want := map[string]tbl{
		// name_upper is generated, so it isn't in the column list.
		"public.authors":   {[]string{"id", "name", "best_book_id"}, []bool{true, false, true}, []string{"id"}, false},
		"public.books":     {[]string{"id", "author_id", "sequel_of", "title", "cover", "meta"}, []bool{true, true, true, false, false, false}, []string{"id"}, false},
		"public.events":    {[]string{"id", "at", "note"}, []bool{true, false, false}, []string{"id", "at"}, true},
		"public.audit_log": {[]string{"book_id", "message", "payload"}, []bool{true, false, false}, nil, false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("introspection:\n got  %+v\n want %+v", got, want)
	}
	var seqs []string
	for _, s := range a.seqs {
		seqs = append(seqs, s.ident)
	}
	if want := []string{"public.authors_id_seq", "public.books_id_seq", "public.events_id_seq"}; !reflect.DeepEqual(seqs, want) {
		t.Fatalf("sequences %v, want %v", seqs, want)
	}

	// ignore_tables removes a table.
	b := open(t, Options{URL: dsn, IgnoreTables: []string{"audit_log", "public.events"}})
	if n := len(b.Tables()); n != 2 {
		t.Fatalf("%d tables with two ignored, want 2", n)
	}
}

type seqState struct {
	last   int64
	called bool
}

func sequences(t *testing.T, c *pgx.Conn) map[string]seqState {
	t.Helper()
	out := map[string]seqState{}
	for _, s := range []string{"authors_id_seq", "books_id_seq", "events_id_seq"} {
		var st seqState
		if err := c.QueryRow(context.Background(), "SELECT last_value, is_called FROM "+s).Scan(&st.last, &st.called); err != nil {
			t.Fatal(err)
		}
		out[s] = st
	}
	return out
}

func TestAC4_2_ResetRestoresExactly(t *testing.T) {
	dsn, c := setup(t)
	a := open(t, Options{URL: dsn, RequireSuperuser: true})
	if _, err := a.Baseline(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	beforeSeqs := sequences(t, c)
	base := a.BaselineState()
	if len(base["public.events"]) != 3 || len(base["public.audit_log"]) != 3 {
		t.Fatalf("baseline %v", base)
	}

	// Change every table and every sequence.
	exec(t, c, "INSERT INTO authors (name) VALUES ('new')")
	exec(t, c, "UPDATE authors SET name = 'changed' WHERE id = 1")
	exec(t, c, "INSERT INTO books (author_id, title, cover) VALUES (2, E'x\\\\y\\nz', '\\xdead'::bytea)")
	exec(t, c, "DELETE FROM books WHERE id = 2")
	exec(t, c, "UPDATE books SET meta = '{\"changed\": true}' WHERE id = 1")
	exec(t, c, "INSERT INTO events (at, note) VALUES ('2026-07-01', 'later')")
	exec(t, c, "DELETE FROM events WHERE at = '2027-02-04'")
	exec(t, c, "DELETE FROM audit_log WHERE message IS NULL")
	exec(t, c, "INSERT INTO audit_log VALUES (3, E'tab\\there', '[]')")
	exec(t, c, "SELECT nextval('events_id_seq'), nextval('books_id_seq')")
	changed, err := a.Raw(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if changed.Equal(base) {
		t.Fatal("the changes didn't change the state")
	}

	if err := a.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := a.Raw(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tb := range a.Tables() {
		got, want := sortedCopy(after[tb.Name]), sortedCopy(base[tb.Name])
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s after reset:\n%q\nbaseline:\n%q", tb.Name, got, want)
		}
	}
	if afterSeqs := sequences(t, c); !reflect.DeepEqual(afterSeqs, beforeSeqs) {
		t.Fatalf("sequences after reset %v, want %v", afterSeqs, beforeSeqs)
	}
	// The generated column is recomputed, and the deferrable foreign key holds.
	var upper string
	if err := c.QueryRow(ctx, "SELECT name_upper FROM authors WHERE id = 1").Scan(&upper); err != nil || upper != "URSULA" {
		t.Fatalf("name_upper %q, %v", upper, err)
	}
	// New rows get the same IDs as after the baseline.
	var id int
	if err := c.QueryRow(ctx, "INSERT INTO authors (name) VALUES ('again') RETURNING id").Scan(&id); err != nil || id != 3 {
		t.Fatalf("next identity %d, %v; want 3", id, err)
	}

	// A sequence that was never called is restored to its start.
	exec(t, c, "CREATE SEQUENCE fresh_seq START 40")
	b := open(t, Options{URL: dsn})
	if _, err := b.Baseline(ctx); err != nil {
		t.Fatal(err)
	}
	exec(t, c, "SELECT nextval('fresh_seq')")
	if err := b.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	var next int
	if err := c.QueryRow(ctx, "SELECT nextval('fresh_seq')").Scan(&next); err != nil || next != 40 {
		t.Fatalf("fresh_seq gave %d after reset, want 40", next)
	}
}

func TestAC4_3_CanonicalMasksAndSorts(t *testing.T) {
	dsn, _ := setup(t)
	a := open(t, Options{URL: dsn, IgnoreColumns: []string{"books.meta", "public.events.note"}})
	raw := State{
		"public.authors":   {"2\tOctavia\t3", "1\tUrsula\t1"},
		"public.books":     {"9\t1\t\\N\tT\t\\N\t{}"},
		"public.events":    {"5\t2026-01-01\tx"},
		"public.audit_log": {"1\tb\t\\N", "1\ta\t\\N"},
	}
	noise := []Column{{Table: "public.audit_log", Name: "payload", Index: 2}}
	got := a.Canonical(raw, noise)
	want := Canon{
		"public.authors":   {"∗\tOctavia\t∗", "∗\tUrsula\t∗"},
		"public.books":     {"∗\t∗\t∗\tT\t\\N\t∗"},
		"public.events":    {"∗\t2026-01-01\t∗"},
		"public.audit_log": {"∗\ta\t∗", "∗\tb\t∗"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("canonical:\n got  %q\n want %q", got, want)
	}
	// Multisets: duplicate rows count.
	dup := Canon{"t": {"a", "a"}}
	if dup.Equal(Canon{"t": {"a"}}) {
		t.Fatal("a duplicated row compared equal to a single one")
	}
	// exact_ids keeps surrogate values.
	b := open(t, Options{URL: dsn, ExactIDs: true})
	if got := b.Canonical(raw, nil)["public.authors"][0]; got != "1\tUrsula\t1" {
		t.Fatalf("exact_ids canonical %q", got)
	}
}

func TestAC4_4_NoiseColumnsFromTwoRuns(t *testing.T) {
	dsn, _ := setup(t)
	a := open(t, Options{URL: dsn})
	run1 := State{
		"public.authors":   {"1\tUrsula\t1"},
		"public.books":     {"1\t1\t\\N\tT\t\\N\t{\"at\": \"10:00:01\"}"},
		"public.events":    {},
		"public.audit_log": {"1\tcreated\t\\N"},
	}
	run2 := State{
		"public.authors":   {"7\tUrsula\t7"}, // surrogate values differ, but they're masked anyway
		"public.books":     {"1\t1\t\\N\tT\t\\N\t{\"at\": \"10:00:02\"}"},
		"public.events":    {},
		"public.audit_log": {"1\tcreated\t\\N"},
	}
	noise := a.NoiseColumns(run1, run2)
	if len(noise) != 1 || noise[0].String() != "public.books.meta" || noise[0].Index != 5 {
		t.Fatalf("noise columns %v, want public.books.meta", noise)
	}
	if !a.Canonical(run1, noise).Equal(a.Canonical(run2, noise)) {
		t.Fatal("the two runs still differ once noise is masked")
	}
}

func TestAC4_4_UnstableBaseline(t *testing.T) {
	dsn, _ := setup(t)
	a := open(t, Options{URL: dsn})
	run1 := State{"public.authors": {"1\tUrsula\t1"}, "public.books": {}, "public.events": {}, "public.audit_log": {}}
	run2 := State{"public.authors": {"1\tUrsula\t1", "2\tUrsula\t1"}, "public.books": {}, "public.events": {}, "public.audit_log": {}}
	noise := a.NoiseColumns(run1, run2)
	if a.Canonical(run1, noise).Equal(a.Canonical(run2, noise)) {
		t.Fatal("runs with different row counts compared equal: unstable-baseline would be missed")
	}
}

func TestDiffPicksClosestSerialState(t *testing.T) {
	serial1 := Canon{"public.orders": {"∗\tGIFT50\t5000"}, "public.gift_cards": {"GIFT50\t0"}}
	serial2 := Canon{"public.orders": {}, "public.gift_cards": {"GIFT50\t5000"}}
	state := Canon{"public.orders": {"∗\tGIFT50\t5000", "∗\tGIFT50\t5000"}, "public.gift_cards": {"GIFT50\t0"}}
	d := Diff(state, serial1, serial2)
	if len(d) != 1 || d[0].Table != "public.orders" || d[0].SerialRows != 1 || d[0].Rows != 2 || len(d[0].Added) != 1 || len(d[0].Removed) != 0 {
		t.Fatalf("diff %+v", d)
	}
	if Diff(serial2, serial1, serial2) != nil {
		t.Fatal("a serial state differs from itself")
	}
}

func TestAC4_6_ResetBlockedNamesBackend(t *testing.T) {
	dsn, _ := setup(t)
	a := open(t, Options{URL: dsn})
	ctx := context.Background()
	if _, err := a.Baseline(ctx); err != nil {
		t.Fatal(err)
	}
	other, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(ctx)
	var pid int32
	if err := other.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	exec(t, other, "BEGIN")
	exec(t, other, "SELECT count(*) FROM books")
	start := time.Now()
	err = a.Reset(ctx)
	var be *BlockedError
	if !errors.As(err, &be) {
		t.Fatalf("Reset error %v, want a BlockedError", err)
	}
	if el := time.Since(start); el < 4*time.Second || el > 15*time.Second {
		t.Fatalf("the reset gave up after %v, want about 5s", el)
	}
	found := false
	for _, b := range be.Blockers {
		if b.PID == pid && b.State == "idle in transaction" && strings.Contains(b.Query, "SELECT count(*) FROM books") {
			found = true
		}
	}
	if !found || !strings.Contains(be.Error(), fmt.Sprint(pid)) {
		t.Fatalf("blockers %+v don't name backend %d: %v", be.Blockers, pid, be)
	}
	exec(t, other, "ROLLBACK")
	if err := a.Reset(ctx); err != nil {
		t.Fatalf("reset after the blocker left: %v", err)
	}
}

func TestAC9_1_RemoteHostRefused(t *testing.T) {
	for _, host := range []string{"10.0.0.5", "db.example.com", "192.168.1.2"} {
		_, err := Open(context.Background(), Options{URL: "postgres://u@" + host + ":5432/db"})
		var ge *GuardError
		if !errors.As(err, &ge) || !strings.Contains(ge.Msg, "--allow-remote-db") || !strings.Contains(ge.Msg, host) {
			t.Fatalf("host %s: %v, want a guard refusal", host, err)
		}
	}
	for _, host := range []string{"localhost", "127.0.0.1", "127.3.4.5", "::1", "[::1]", "/var/run/postgresql", ""} {
		if !IsLocal(host) {
			t.Fatalf("%q isn't local", host)
		}
	}
	// With --allow-remote-db the guard lets it through (and the connection
	// itself fails here, quickly, on a reserved address).
	_, err := Open(context.Background(), Options{URL: "postgres://u@192.0.2.1:1/db?connect_timeout=1", AllowRemote: true})
	var ge *GuardError
	if err == nil || errors.As(err, &ge) {
		t.Fatalf("with AllowRemote: %v, want a connection error", err)
	}
}

func TestAC9_2_NonSuperuserRefused(t *testing.T) {
	dsn, c := setup(t)
	role := "rp_plain_" + strings.TrimPrefix(dsnDB(dsn), "rp_test_")
	exec(t, c, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD 'plain' NOSUPERUSER", role))
	t.Cleanup(func() {
		ctx := context.Background()
		if cc, err := pgx.Connect(ctx, dsn); err == nil {
			_, _ = cc.Exec(ctx, "DROP OWNED BY "+role)
			_, _ = cc.Exec(ctx, "DROP ROLE "+role)
			_ = cc.Close(ctx)
		}
	})
	u, _ := url.Parse(dsn)
	u.User = url.UserPassword(role, "plain")
	_, err := Open(context.Background(), Options{URL: u.String(), RequireSuperuser: true})
	var ge *GuardError
	if !errors.As(err, &ge) || !strings.Contains(ge.Msg, `reset = "command"`) {
		t.Fatalf("non-superuser: %v, want a refusal suggesting reset = \"command\"", err)
	}
	// reset = "command" doesn't need a superuser.
	a, err := Open(context.Background(), Options{URL: u.String()})
	if err != nil {
		t.Fatal(err)
	}
	_ = a.Close()
}

func dsnDB(dsn string) string {
	u, _ := url.Parse(dsn)
	return strings.TrimPrefix(u.Path, "/")
}

func TestAC9_3_SizeGuard(t *testing.T) {
	dsn, c := setup(t)
	exec(t, c, "INSERT INTO audit_log (message) SELECT 'row ' || g FROM generate_series(1, 100) g")
	// 3 authors... the seed has 2 + 3 + 3 + 103 = 111 rows in total.
	a := open(t, Options{URL: dsn, MaxRows: 100})
	_, err := a.Baseline(context.Background())
	var ge *GuardError
	if !errors.As(err, &ge) || !strings.Contains(ge.Msg, "--max-rows") {
		t.Fatalf("100-row limit: %v, want a size guard refusal", err)
	}
	b := open(t, Options{URL: dsn, MaxRows: 200})
	if _, err := b.Baseline(context.Background()); err != nil {
		t.Fatalf("200-row limit: %v", err)
	}
	cc := open(t, Options{URL: dsn, MaxBytes: 1000})
	if _, err := cc.Baseline(context.Background()); !errors.As(err, &ge) || !strings.Contains(ge.Msg, "MiB") {
		t.Fatalf("1000-byte limit: %v, want a size guard refusal", err)
	}
	if DefaultMaxRows != 100_000 || DefaultMaxBytes != 50<<20 {
		t.Fatal("default limits changed")
	}
}

func TestAC9_4_TruncationNotice(t *testing.T) {
	dsn, _ := setup(t)
	a := open(t, Options{URL: dsn})
	notice, err := a.Baseline(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(dsn)
	for _, want := range []string{"truncate and restore 4 tables", fmt.Sprintf("%q", dsnDB(dsn)), u.Host} {
		if !strings.Contains(notice, want) {
			t.Fatalf("notice %q lacks %q", notice, want)
		}
	}
}

func TestBlockedByFindsWaiter(t *testing.T) {
	dsn, c := setup(t)
	a := open(t, Options{URL: dsn})
	ctx := context.Background()
	holder, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(ctx)
	var hpid, wpid uint32
	_ = holder.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&hpid)
	_ = c.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&wpid)
	exec(t, holder, "BEGIN")
	exec(t, holder, "UPDATE authors SET name = 'x' WHERE id = 1")
	done := make(chan error, 1)
	go func() {
		_, err := c.Exec(ctx, "UPDATE authors SET name = 'y' WHERE id = 1")
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		pids, err := a.BlockedBy(ctx, hpid)
		if err != nil {
			t.Fatal(err)
		}
		if len(pids) == 1 && uint32(pids[0]) == wpid { //nolint:gosec // PIDs are positive
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("BlockedBy(%d) = %v, want [%d]", hpid, pids, wpid)
		}
		time.Sleep(10 * time.Millisecond)
	}
	exec(t, holder, "COMMIT")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if pids, _ := a.BlockedBy(ctx, hpid); len(pids) != 0 {
		t.Fatalf("still blocked: %v", pids)
	}
}

func TestRedact(t *testing.T) {
	cases := map[string]string{
		"postgres://u:secret@127.0.0.1:5432/db":     "postgres://u:****@127.0.0.1:5432/db",
		"postgres://u@127.0.0.1/db":                 "postgres://u@127.0.0.1/db",
		"host=/tmp user=u password=secret dbname=x": "host=/tmp user=u password=**** dbname=x",
	}
	for in, want := range cases {
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}
