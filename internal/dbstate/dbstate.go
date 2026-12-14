// Package dbstate owns raceproof's admin connection to the real database:
// the safety guards, introspection, the baseline snapshot and its exact
// restore, raw and canonical states, and lock queries. No other package sends
// SQL to the real database.
package dbstate

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Default guard limits (SPEC §3.2 F9).
const (
	DefaultMaxRows  = 100_000
	DefaultMaxBytes = 50 << 20
	// MaskValue replaces masked values in the canonical state.
	MaskValue = "∗"
)

// Options configure Open.
type Options struct {
	URL           string
	Schemas       []string // default ["public"]
	IgnoreTables  []string // "schema.table" or "table"
	IgnoreColumns []string // "table.column" or "schema.table.column"
	ExactIDs      bool
	AllowRemote   bool
	// RequireSuperuser is set for reset = "snapshot" (AC9.2).
	RequireSuperuser bool
	MaxRows          int   // default DefaultMaxRows
	MaxBytes         int64 // default DefaultMaxBytes
}

// GuardError is a refusal by a safety guard. Its message says what to do.
type GuardError struct{ Msg string }

func (e *GuardError) Error() string { return e.Msg }

// Admin is the admin connection. Its methods must be called from one
// goroutine at a time.
type Admin struct {
	conn   *pgx.Conn
	opts   Options
	host   string
	dbname string

	tables    []*Table
	seqs      []sequence
	baseline  map[string][]byte // table name → COPY output
	baseRows  int
	baseBytes int64
}

// Table is one table that raceproof resets and compares.
type Table struct {
	Name       string   // schema.table, unquoted, for reports
	Ident      string   // quoted, for SQL
	OID        uint32   // pg_class oid
	Columns    []string // in attnum order, without dropped and generated columns
	Surrogate  []bool   // per column: identity, nextval default, or a foreign key to one
	PrimaryKey []string
	Partition  bool // partitioned (relkind p)
	mask       []bool
}

type sequence struct {
	ident      string
	lastValue  *int64
	startValue int64
}

// IsLocal reports whether a host is loopback or a Unix socket directory.
func IsLocal(host string) bool {
	if host == "" || strings.HasPrefix(host, "/") || strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// Password returns the password in a database URL or keyword/value
// connection string, or "".
func Password(raw string) string {
	u, err := url.Parse(raw)
	if err == nil && u.User != nil {
		pw, _ := u.User.Password()
		return pw
	}
	for _, f := range strings.Fields(raw) {
		if v, ok := strings.CutPrefix(f, "password="); ok {
			return strings.Trim(v, "'")
		}
	}
	if u != nil {
		return u.Query().Get("password")
	}
	return ""
}

// Redact returns a database URL with its password replaced by ****.
func Redact(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		if i := strings.Index(raw, "password="); i >= 0 {
			j := strings.IndexAny(raw[i:], " &")
			if j < 0 {
				return raw[:i] + "password=****"
			}
			return raw[:i] + "password=****" + raw[i+j:]
		}
		return raw
	}
	if _, ok := u.User.Password(); ok {
		u.User = url.UserPassword(u.User.Username(), "xxxxPASSWORDxxxx")
		return strings.Replace(u.String(), "xxxxPASSWORDxxxx", "****", 1)
	}
	return raw
}

// Open checks that the database is local (AC9.1), connects to it directly,
// sets lock_timeout (AC4.6) and, for snapshot resets, checks that the user is
// a superuser (AC9.2). It doesn't change anything.
func Open(ctx context.Context, opts Options) (*Admin, error) {
	if len(opts.Schemas) == 0 {
		opts.Schemas = []string{"public"}
	}
	if opts.MaxRows <= 0 {
		opts.MaxRows = DefaultMaxRows
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = DefaultMaxBytes
	}
	cfg, err := pgx.ParseConfig(opts.URL)
	if err != nil {
		return nil, fmt.Errorf("database.url: %w", err)
	}
	hosts := []string{cfg.Host}
	for _, fb := range cfg.Fallbacks {
		hosts = append(hosts, fb.Host)
	}
	for _, h := range hosts {
		if !IsLocal(h) && !opts.AllowRemote {
			return nil, &GuardError{Msg: fmt.Sprintf(
				"refusing database host %q: raceproof truncates and restores tables, so it only uses local databases (localhost, 127.0.0.0/8, ::1 or a Unix socket). Pass --allow-remote-db if this one is disposable", h)}
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(cctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", Redact(opts.URL), err)
	}
	a := &Admin{conn: conn, opts: opts, host: hostPort(cfg), dbname: cfg.Database}
	if _, err := conn.Exec(ctx, "SET lock_timeout = '5s'"); err != nil {
		_ = a.Close()
		return nil, err
	}
	if opts.RequireSuperuser {
		var super bool
		var user string
		if err := conn.QueryRow(ctx, "SELECT rolsuper, rolname FROM pg_roles WHERE rolname = current_user").Scan(&super, &user); err != nil {
			_ = a.Close()
			return nil, err
		}
		if !super {
			_ = a.Close()
			return nil, &GuardError{Msg: fmt.Sprintf(
				"database user %q isn't a superuser: the snapshot reset needs one (it turns off triggers and foreign keys while restoring). Connect as a superuser, or set database.reset = \"command\" with a reset_command that restores your test data", user)}
		}
	}
	return a, nil
}

func hostPort(cfg *pgx.ConnConfig) string {
	if strings.HasPrefix(cfg.Host, "/") {
		return fmt.Sprintf("%s (Unix socket, port %d)", cfg.Host, cfg.Port)
	}
	return net.JoinHostPort(cfg.Host, fmt.Sprint(cfg.Port))
}

// Close closes the admin connection.
func (a *Admin) Close() error {
	if a == nil || a.conn == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return a.conn.Close(ctx)
}

// ServerVersion returns the server's version, such as "19.0".
func (a *Admin) ServerVersion() string {
	v := a.conn.PgConn().ParameterStatus("server_version")
	if i := strings.IndexByte(v, ' '); i > 0 {
		v = v[:i]
	}
	return v
}

// Database returns the database name and its host.
func (a *Admin) Database() (name, host string) { return a.dbname, a.host }

// Tables returns the introspected tables, in name order.
func (a *Admin) Tables() []*Table { return a.tables }

// Introspect reads the tables, columns, surrogate columns, primary keys and
// sequences of the configured schemas (AC4.1).
func (a *Admin) Introspect(ctx context.Context) error {
	rows, err := a.conn.Query(ctx, `
SELECT c.oid, n.nspname, c.relname, format('%I.%I', n.nspname, c.relname), c.relkind = 'p'
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = ANY($1) AND c.relkind IN ('r', 'p') AND NOT c.relispartition
ORDER BY 2, 3`, a.opts.Schemas)
	if err != nil {
		return err
	}
	var tables []*Table
	for rows.Next() {
		var t Table
		var schema, name string
		if err := rows.Scan(&t.OID, &schema, &name, &t.Ident, &t.Partition); err != nil {
			rows.Close()
			return err
		}
		t.Name = schema + "." + name
		if !a.ignoredTable(schema, name) {
			tables = append(tables, &t)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	byOID := map[uint32]*Table{}
	for _, t := range tables {
		byOID[t.OID] = t
		if err := a.readColumns(ctx, t); err != nil {
			return err
		}
	}
	if err := a.followForeignKeys(ctx, byOID); err != nil {
		return err
	}
	for _, t := range tables {
		t.mask = make([]bool, len(t.Columns))
		for i, col := range t.Columns {
			t.mask[i] = (t.Surrogate[i] && !a.opts.ExactIDs) || a.ignoredColumn(t.Name, col)
		}
	}
	a.tables = tables

	seqRows, err := a.conn.Query(ctx, `
SELECT format('%I.%I', schemaname, sequencename), last_value, start_value
FROM pg_sequences WHERE schemaname = ANY($1) ORDER BY 1`, a.opts.Schemas)
	if err != nil {
		return err
	}
	defer seqRows.Close()
	a.seqs = nil
	for seqRows.Next() {
		var s sequence
		if err := seqRows.Scan(&s.ident, &s.lastValue, &s.startValue); err != nil {
			return err
		}
		a.seqs = append(a.seqs, s)
	}
	return seqRows.Err()
}

func (a *Admin) ignoredTable(schema, name string) bool {
	for _, ig := range a.opts.IgnoreTables {
		if ig == schema+"."+name || ig == name {
			return true
		}
	}
	return false
}

func (a *Admin) ignoredColumn(table, column string) bool {
	short := table[strings.IndexByte(table, '.')+1:]
	for _, ig := range a.opts.IgnoreColumns {
		if ig == table+"."+column || ig == short+"."+column {
			return true
		}
	}
	return false
}

func (a *Admin) readColumns(ctx context.Context, t *Table) error {
	rows, err := a.conn.Query(ctx, `
SELECT a.attname, a.attidentity <> '', coalesce(pg_get_expr(d.adbin, d.adrelid), '') LIKE 'nextval(%'
FROM pg_attribute a
LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
WHERE a.attrelid = $1 AND a.attnum > 0 AND NOT a.attisdropped AND a.attgenerated = ''
ORDER BY a.attnum`, t.OID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var name string
		var ident, nextval bool
		if err := rows.Scan(&name, &ident, &nextval); err != nil {
			rows.Close()
			return err
		}
		t.Columns = append(t.Columns, name)
		t.Surrogate = append(t.Surrogate, ident || nextval)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	pk, err := a.conn.Query(ctx, `
SELECT a.attname FROM pg_index i
JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS k(attnum, ord) ON true
JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
WHERE i.indrelid = $1 AND i.indisprimary ORDER BY k.ord`, t.OID)
	if err != nil {
		return err
	}
	defer pk.Close()
	for pk.Next() {
		var col string
		if err := pk.Scan(&col); err != nil {
			return err
		}
		t.PrimaryKey = append(t.PrimaryKey, col)
	}
	return pk.Err()
}

// followForeignKeys marks every foreign-key column that references a
// surrogate column as surrogate, until nothing changes.
func (a *Admin) followForeignKeys(ctx context.Context, byOID map[uint32]*Table) error {
	type fk struct {
		from, to         uint32
		fromCols, toCols []string
	}
	rows, err := a.conn.Query(ctx, `
SELECT c.conrelid::oid, c.confrelid::oid,
  array(SELECT attname FROM unnest(c.conkey) WITH ORDINALITY k(n, o) JOIN pg_attribute ON attrelid = c.conrelid AND attnum = k.n ORDER BY k.o),
  array(SELECT attname FROM unnest(c.confkey) WITH ORDINALITY k(n, o) JOIN pg_attribute ON attrelid = c.confrelid AND attnum = k.n ORDER BY k.o)
FROM pg_constraint c
WHERE c.contype = 'f' AND c.conparentid = 0`)
	if err != nil {
		return err
	}
	var fks []fk
	for rows.Next() {
		var f fk
		if err := rows.Scan(&f.from, &f.to, &f.fromCols, &f.toCols); err != nil {
			rows.Close()
			return err
		}
		fks = append(fks, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	colIndex := func(t *Table, name string) int {
		for i, c := range t.Columns {
			if c == name {
				return i
			}
		}
		return -1
	}
	for changed := true; changed; {
		changed = false
		for _, f := range fks {
			from, to := byOID[f.from], byOID[f.to]
			if from == nil || to == nil {
				continue
			}
			for i := range f.fromCols {
				if i >= len(f.toCols) {
					break
				}
				ti, fi := colIndex(to, f.toCols[i]), colIndex(from, f.fromCols[i])
				if ti >= 0 && fi >= 0 && to.Surrogate[ti] && !from.Surrogate[fi] {
					from.Surrogate[fi] = true
					changed = true
				}
			}
		}
	}
	return nil
}

func (t *Table) copyOutSQL() string {
	cols := make([]string, len(t.Columns))
	for i, c := range t.Columns {
		cols[i] = pgx.Identifier{c}.Sanitize()
	}
	return fmt.Sprintf("COPY (SELECT %s FROM %s) TO STDOUT", strings.Join(cols, ", "), t.Ident)
}

func (t *Table) copyInSQL() string {
	cols := make([]string, len(t.Columns))
	for i, c := range t.Columns {
		cols[i] = pgx.Identifier{c}.Sanitize()
	}
	return fmt.Sprintf("COPY %s (%s) FROM STDIN", t.Ident, strings.Join(cols, ", "))
}

// countingWriter counts bytes and lines, and fails once a limit is passed.
type countingWriter struct {
	b              strings.Builder
	rows           int
	bytes          int64
	maxRows        int
	maxBytes       int64
	rowsSoFar      int
	bytesSoFar     int64
	errRows, errSz bool
}

func (w *countingWriter) Write(p []byte) (int, error) {
	w.b.Write(p)
	w.bytes += int64(len(p))
	for _, c := range p {
		if c == '\n' {
			w.rows++
		}
	}
	if w.maxRows > 0 && w.rowsSoFar+w.rows > w.maxRows {
		w.errRows = true
		return 0, errTooBig
	}
	if w.maxBytes > 0 && w.bytesSoFar+w.bytes > w.maxBytes {
		w.errSz = true
		return 0, errTooBig
	}
	return len(p), nil
}

var errTooBig = errors.New("dbstate: baseline too big")

// Baseline copies every table into memory, enforcing the size guard (AC9.3).
// It returns the notice of AC9.4, which the caller prints before the first
// reset.
func (a *Admin) Baseline(ctx context.Context) (string, error) {
	a.baseline = map[string][]byte{}
	a.baseRows, a.baseBytes = 0, 0
	for _, t := range a.tables {
		w := &countingWriter{maxRows: a.opts.MaxRows, maxBytes: a.opts.MaxBytes, rowsSoFar: a.baseRows, bytesSoFar: a.baseBytes}
		_, err := a.conn.PgConn().CopyTo(ctx, w, t.copyOutSQL())
		if w.errRows {
			return "", &GuardError{Msg: fmt.Sprintf(
				"the database holds more than %d rows (reached in %s): raceproof is meant for small test databases. Pass --max-rows N to raise the limit", a.opts.MaxRows, t.Name)}
		}
		if w.errSz {
			return "", &GuardError{Msg: fmt.Sprintf(
				"the database holds more than %d MiB of table data (reached in %s): raceproof is meant for small test databases", a.opts.MaxBytes>>20, t.Name)}
		}
		if err != nil {
			return "", fmt.Errorf("copy %s: %w", t.Name, err)
		}
		a.baseline[t.Name] = []byte(w.b.String())
		a.baseRows += w.rows
		a.baseBytes += w.bytes
	}
	return a.Notice(), nil
}

// Notice says which database, on which host, will have how many tables
// truncated and restored (AC9.4).
func (a *Admin) Notice() string {
	return fmt.Sprintf("raceproof will truncate and restore %d tables (%d rows) in database %q on %s between runs",
		len(a.tables), a.baseRows, a.dbname, a.host)
}

// Blocker is a backend that holds a lock the reset needs.
type Blocker struct {
	PID   int32
	State string
	Query string
}

// BlockedError reports that the reset couldn't get its locks in time.
type BlockedError struct {
	Blockers []Blocker
	Err      error
}

func (e *BlockedError) Error() string {
	var b strings.Builder
	b.WriteString("the reset couldn't lock the tables within 5s (lock_timeout)")
	if len(e.Blockers) == 0 {
		b.WriteString("; no blocking backend was found")
	} else {
		b.WriteString("; blocked by:")
		for _, bl := range e.Blockers {
			fmt.Fprintf(&b, "\n  backend %d (%s): %s", bl.PID, bl.State, bl.Query)
		}
		b.WriteString("\nAn app connection left idle in a transaction holds locks; make the app commit or roll back")
	}
	return b.String()
}

func (e *BlockedError) Unwrap() error { return e.Err }

// Reset restores the baseline exactly (§6.4).
func (a *Admin) Reset(ctx context.Context) error {
	if a.baseline == nil {
		return errors.New("dbstate: Reset before Baseline")
	}
	err := a.reset(ctx)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
		blockers, berr := a.lockHolders(ctx)
		if berr != nil {
			return fmt.Errorf("%w (and listing the blockers failed: %w)", err, berr)
		}
		return &BlockedError{Blockers: blockers, Err: err}
	}
	if errors.As(err, &pgErr) && pgErr.Code == "0A000" && strings.Contains(pgErr.Message, "truncate") {
		return fmt.Errorf("the reset can't truncate the tables: %s %s. Add the referencing table to database.schemas, or the referenced one to compare.ignore_tables", pgErr.Message, pgErr.Detail)
	}
	return err
}

func (a *Admin) reset(ctx context.Context) error {
	tx, err := a.conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SET LOCAL session_replication_role = replica"); err != nil {
		return err
	}
	if len(a.tables) > 0 {
		idents := make([]string, len(a.tables))
		for i, t := range a.tables {
			idents[i] = t.Ident
		}
		if _, err := tx.Exec(ctx, "TRUNCATE "+strings.Join(idents, ", ")); err != nil {
			return err
		}
	}
	for _, t := range a.tables {
		data := a.baseline[t.Name]
		if len(data) == 0 {
			continue
		}
		if _, err := a.conn.PgConn().CopyFrom(ctx, strings.NewReader(string(data)), t.copyInSQL()); err != nil {
			return fmt.Errorf("restore %s: %w", t.Name, err)
		}
	}
	for _, s := range a.seqs {
		var err error
		if s.lastValue != nil {
			_, err = tx.Exec(ctx, "SELECT setval($1::regclass, $2, true)", s.ident, *s.lastValue)
		} else {
			_, err = tx.Exec(ctx, "SELECT setval($1::regclass, $2, false)", s.ident, s.startValue)
		}
		if err != nil {
			return fmt.Errorf("restore sequence %s: %w", s.ident, err)
		}
	}
	return tx.Commit(ctx)
}

// lockHolders lists the backends that hold a lock on one of the tables.
func (a *Admin) lockHolders(ctx context.Context) ([]Blocker, error) {
	oids := make([]uint32, len(a.tables))
	for i, t := range a.tables {
		oids[i] = t.OID
	}
	rows, err := a.conn.Query(ctx, `
SELECT DISTINCT a.pid, coalesce(a.state, ''), left(coalesce(a.query, ''), 200)
FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
LEFT JOIN pg_inherits i ON i.inhrelid = l.relation
WHERE l.granted AND l.pid <> pg_backend_pid()
  AND (l.relation = ANY($1::oid[]) OR i.inhparent = ANY($1::oid[]))
ORDER BY 1`, oids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Blocker
	for rows.Next() {
		var b Blocker
		if err := rows.Scan(&b.PID, &b.State, &b.Query); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// BlockedBy returns the backends that are waiting for a lock held by pid.
func (a *Admin) BlockedBy(ctx context.Context, pid uint32) ([]int32, error) {
	rows, err := a.conn.Query(ctx, "SELECT pid FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)) ORDER BY 1", int32(pid)) //nolint:gosec // backend PIDs fit in int32
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int32
	for rows.Next() {
		var p int32
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// State is a raw database state: each table's COPY output lines, unsorted.
type State map[string][]string

// Raw reads every table's current rows.
func (a *Admin) Raw(ctx context.Context) (State, error) {
	st := State{}
	for _, t := range a.tables {
		var b strings.Builder
		if _, err := a.conn.PgConn().CopyTo(ctx, &b, t.copyOutSQL()); err != nil {
			return nil, fmt.Errorf("copy %s: %w", t.Name, err)
		}
		st[t.Name] = splitLines(b.String())
	}
	return st, nil
}

// BaselineState returns the baseline as a State.
func (a *Admin) BaselineState() State {
	st := State{}
	for _, t := range a.tables {
		st[t.Name] = splitLines(string(a.baseline[t.Name]))
	}
	return st
}

func splitLines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return []string{}
	}
	return strings.Split(s, "\n")
}

// Equal reports whether two raw states hold the same rows, ignoring order.
func (s State) Equal(o State) bool {
	if len(s) != len(o) {
		return false
	}
	for name, lines := range s {
		other, ok := o[name]
		if !ok || len(lines) != len(other) {
			return false
		}
		a, b := sortedCopy(lines), sortedCopy(other)
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
	}
	return true
}

func sortedCopy(lines []string) []string {
	out := append([]string(nil), lines...)
	sort.Strings(out)
	return out
}
