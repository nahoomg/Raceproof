package wire

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nahoomg/raceproof/internal/pgtemp"
)

func startupPacket(code uint32) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint32(b[0:4], 8)
	binary.BigEndian.PutUint32(b[4:8], code)
	return b
}

func TestAC1_1_SSLRequestGetsN(t *testing.T) {
	h := newHarness(t, "", "")
	u, _ := url.Parse(h.pxURL)
	for _, code := range []uint32{codeSSLRequest, codeGSSENCRequest} {
		d := net.Dialer{Timeout: 5 * time.Second}
		c, err := d.DialContext(context.Background(), "tcp", u.Host)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Write(startupPacket(code)); err != nil {
			t.Fatal(err)
		}
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		reply := make([]byte, 1)
		if _, err := io.ReadFull(c, reply); err != nil {
			t.Fatal(err)
		}
		if reply[0] != 'N' {
			t.Fatalf("code %d: reply %q, want N", code, reply)
		}
		// Nothing else follows the N.
		_ = c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		if n, _ := c.Read(reply); n != 0 {
			t.Fatalf("code %d: extra bytes after N", code)
		}
		_ = c.Close()
	}
	for _, mode := range []string{"prefer", "disable"} {
		conn := h.connect(withParam(h.pxURL, "sslmode", mode))
		var one int
		if err := conn.QueryRow(context.Background(), "SELECT 1").Scan(&one); err != nil || one != 1 {
			t.Fatalf("sslmode=%s: %v", mode, err)
		}
	}
}

func TestAC1_1_SSLModeRequireFails(t *testing.T) {
	h := newHarness(t, "", "")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := pgx.Connect(ctx, withParam(h.pxURL, "sslmode", "require"))
	if err == nil {
		_ = c.Close(ctx)
		t.Fatal("sslmode=require connected through a plaintext proxy")
	}
}

// TestAC1_2_BytesUnchanged tees both sides of a proxied session and compares
// what the client sent with what the server received, and the reverse.
func TestAC1_2_BytesUnchanged(t *testing.T) {
	dbURL := pgtemp.ForTest(t)
	u, _ := url.Parse(dbURL)
	rec := newRecorder(t, u.Host)
	h := newHarness(t, dbURL, rec.addr())

	var mu sync.Mutex
	var wrote, read bytes.Buffer
	cfg, err := pgx.ParseConfig(withParam(h.pxURL, "sslmode", "disable"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		d := net.Dialer{}
		c, err := d.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return teeConn{Conn: c, mu: &mu, wrote: &wrote, readB: &read}, nil
	}
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}

	must := func(_ pgconn.CommandTag, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// Simple query.
	must(conn.Exec(ctx, "CREATE TABLE t (id int, b bytea, s text)"))
	// Extended query with binary parameters.
	must(conn.Exec(ctx, "INSERT INTO t VALUES ($1, $2, $3)", 7, []byte{0, 1, 2, 255}, "x"))
	var got []byte
	if err := conn.QueryRow(ctx, "SELECT b FROM t WHERE id = $1", 7).Scan(&got); err != nil || !bytes.Equal(got, []byte{0, 1, 2, 255}) {
		t.Fatalf("binary round trip: %v %v", got, err)
	}
	// COPY in and out.
	if _, err := conn.PgConn().CopyFrom(ctx, strings.NewReader("1\t\\\\x00\ta\n2\t\\N\tb\n"), "COPY t FROM STDIN"); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := conn.PgConn().CopyTo(ctx, &out, "COPY t TO STDOUT"); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "\n") != 3 {
		t.Fatalf("COPY TO: %q", out.String())
	}
	// LISTEN and NOTIFY.
	must(conn.Exec(ctx, "LISTEN chan"))
	must(conn.Exec(ctx, "NOTIFY chan, 'hello'"))
	nctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	n, err := conn.WaitForNotification(nctx)
	cancel()
	if err != nil || n.Payload != "hello" {
		t.Fatalf("notification: %v %v", n, err)
	}
	// A 2 MiB text value.
	big := strings.Repeat("raceproof ", 2<<20/10)
	must(conn.Exec(ctx, "INSERT INTO t (id, s) VALUES ($1, $2)", 9, big))
	var back string
	if err := conn.QueryRow(ctx, "SELECT s FROM t WHERE id = 9").Scan(&back); err != nil || back != big {
		t.Fatalf("big value: %d bytes, %v", len(back), err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal(err)
	}

	snapshot := func() (cw, cr, sr, ss []byte) {
		mu.Lock()
		cw, cr = bytes.Clone(wrote.Bytes()), bytes.Clone(read.Bytes())
		mu.Unlock()
		sr, ss = rec.bytes()
		return
	}
	waitFor(t, 5*time.Second, "all bytes to arrive", func() bool {
		cw, cr, sr, ss := snapshot()
		return len(cw) == len(sr) && len(cr) == len(ss)
	})
	cw, cr, sr, ss := snapshot()
	if !bytes.Equal(cw, sr) {
		t.Fatalf("client sent %d bytes, server received %d, and they differ", len(cw), len(sr))
	}
	if !bytes.Equal(ss, cr) {
		t.Fatalf("server sent %d bytes, client received %d, and they differ", len(ss), len(cr))
	}
	if len(cw) < 2<<20 {
		t.Fatalf("only %d bytes sent; the big value didn't go through", len(cw))
	}
}

// firstAuthRequest returns the code of the first Authentication message the
// server sent.
func firstAuthRequest(t *testing.T, toClient []byte) uint32 {
	t.Helper()
	b := toClient
	for len(b) >= 5 {
		l := int(binary.BigEndian.Uint32(b[1:5]))
		if b[0] == 'R' && len(b) >= 9 {
			return binary.BigEndian.Uint32(b[5:9])
		}
		if l < 4 || len(b) < 1+l {
			break
		}
		b = b[1+l:]
	}
	t.Fatal("no Authentication message from the server")
	return 0
}

func TestAC1_3_SCRAMPassesThrough(t *testing.T) {
	dbURL := pgtemp.ForTest(t)
	u, _ := url.Parse(dbURL)
	if _, ok := u.User.Password(); !ok {
		t.Skip("the test server uses trust authentication; SCRAM needs RACEPROOF_TEST_DATABASE_URL or `make db`")
	}
	rec := newRecorder(t, u.Host)
	h := newHarness(t, dbURL, rec.addr())
	conn := h.connect(withParam(h.pxURL, "sslmode", "prefer"))
	var user string
	if err := conn.QueryRow(context.Background(), "SELECT current_user").Scan(&user); err != nil {
		t.Fatal(err)
	}
	_, toClient := rec.bytes()
	if code := firstAuthRequest(t, toClient); code != 10 {
		t.Fatalf("server asked for authentication %d, want 10 (SASL)", code)
	}
	if !bytes.Contains(toClient, []byte("SCRAM-SHA-256")) {
		t.Fatal("server didn't offer SCRAM-SHA-256")
	}
}

func TestAC1_3_TrustPassesThrough(t *testing.T) {
	server := pgtemp.Temporary(t)
	dbURL := pgtemp.CreateDatabase(t, server)
	u, _ := url.Parse(dbURL)
	rec := newRecorder(t, u.Host)
	h := newHarness(t, dbURL, rec.addr())
	conn := h.connect(h.pxURL)
	var one int
	if err := conn.QueryRow(context.Background(), "SELECT 1").Scan(&one); err != nil {
		t.Fatal(err)
	}
	_, toClient := rec.bytes()
	if code := firstAuthRequest(t, toClient); code != 0 {
		t.Fatalf("server asked for authentication %d, want 0 (trust)", code)
	}
}

func TestAC1_4_BackendPIDMatches(t *testing.T) {
	h := newHarness(t, "", "")
	ctx := context.Background()
	for _, proto := range []string{"3.0", "3.2"} {
		conn := h.connect(withParam(h.pxURL, "max_protocol_version", proto))
		mark := h.proxy.Mark()
		var pid uint32
		if err := conn.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
			t.Fatal(err)
		}
		evs := h.proxy.Events(mark)
		if len(evs) != 1 {
			t.Fatalf("protocol %s: %d events, want 1", proto, len(evs))
		}
		if evs[0].PID != pid || pid == 0 {
			t.Fatalf("protocol %s: event PID %d, pg_backend_pid() %d", proto, evs[0].PID, pid)
		}
		var server string
		_ = conn.QueryRow(ctx, "SHOW server_version_num").Scan(&server)
		t.Logf("protocol %s requested, server %s, PID %d, secret key %d bytes", proto, server, pid, len(conn.PgConn().SecretKey()))
	}
}

func TestAC1_5_SimpleProtocolEvents(t *testing.T) {
	h := newHarness(t, "", "")
	ctx := context.Background()
	conn := h.connect(h.pxURL)
	mark := h.proxy.Mark()
	for _, q := range []string{"begin", "CREATE TABLE s (x int)", "INSERT INTO s VALUES (1)", "commit"} {
		if _, err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	evs := h.proxy.Events(mark)
	want := []struct {
		sql, tag string
		inTx     bool
	}{
		{"begin", "BEGIN", true},
		{"CREATE TABLE s (x int)", "CREATE TABLE", true},
		{"INSERT INTO s VALUES (1)", "INSERT 0 1", true},
		{"commit", "COMMIT", false},
	}
	if len(evs) != len(want) {
		t.Fatalf("%d events, want %d: %+v", len(evs), len(want), evs)
	}
	for i, w := range want {
		e := evs[i]
		if e.SQL != w.sql || e.Tag != w.tag || e.InTx != w.inTx || e.PID == 0 || e.Conn == 0 || e.At.IsZero() {
			t.Errorf("event %d = %+v, want %+v", i, e, w)
		}
	}
	if evs[2].Fingerprint != "INSERT INTO s VALUES (?)" {
		t.Errorf("fingerprint %q", evs[2].Fingerprint)
	}
}

func TestAC1_5_ExtendedProtocolEvents(t *testing.T) {
	h := newHarness(t, "", "")
	ctx := context.Background()
	conn := h.connect(h.pxURL)
	if _, err := conn.Exec(ctx, "CREATE TABLE e (x int)"); err != nil {
		t.Fatal(err)
	}
	mark := h.proxy.Mark()
	// Named prepared statement (statement cache) and unnamed (exec mode).
	if _, err := conn.Exec(ctx, "INSERT INTO e VALUES ($1)", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "INSERT INTO e VALUES ($1)", 2); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "UPDATE e SET x = x + $1", pgx.QueryExecModeExec, 10); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM e WHERE x > $1", pgx.QueryExecModeDescribeExec, 0).Scan(&n); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	evs := h.proxy.Events(mark)
	want := []struct{ sql, tag string }{
		{"INSERT INTO e VALUES ($1)", "INSERT 0 1"},
		{"INSERT INTO e VALUES ($1)", "INSERT 0 1"},
		{"UPDATE e SET x = x + $1", "UPDATE 2"},
		{"SELECT count(*) FROM e WHERE x > $1", "SELECT 1"},
	}
	if len(evs) != len(want) {
		t.Fatalf("%d events, want %d: %+v", len(evs), len(want), evs)
	}
	for i, w := range want {
		if evs[i].SQL != w.sql || evs[i].Tag != w.tag || evs[i].InTx {
			t.Errorf("event %d = %+v, want %+v", i, evs[i], w)
		}
	}
}

func TestAC1_5_MultiStatementQuery(t *testing.T) {
	h := newHarness(t, "", "")
	ctx := context.Background()
	conn := h.connect(h.pxURL)
	mark := h.proxy.Mark()
	q := "CREATE TABLE m (x int); INSERT INTO m VALUES (1), (2); SELECT * FROM m"
	if err := conn.PgConn().Exec(ctx, q).Close(); err != nil {
		t.Fatal(err)
	}
	evs := h.proxy.Events(mark)
	tags := []string{"CREATE TABLE", "INSERT 0 2", "SELECT 2"}
	if len(evs) != 3 {
		t.Fatalf("%d events: %+v", len(evs), evs)
	}
	for i, tag := range tags {
		if evs[i].SQL != q || evs[i].Tag != tag {
			t.Errorf("event %d = %+v, want tag %q and the whole query", i, evs[i], tag)
		}
	}
}

func TestAC1_5_ErrorEventHasSQLSTATE(t *testing.T) {
	h := newHarness(t, "", "")
	ctx := context.Background()
	conn := h.connect(h.pxURL)
	mark := h.proxy.Mark()
	if _, err := conn.Exec(ctx, "SELECT 1/0"); err == nil {
		t.Fatal("no error")
	}
	// Unprepared, so the Execute is in flight when the error arrives.
	if _, err := conn.Exec(ctx, "SELECT * FROM missing_table WHERE x = $1", pgx.QueryExecModeExec, 1); err == nil {
		t.Fatal("no error")
	}
	if _, err := conn.Exec(ctx, "begin"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "SELECT 1/0"); err == nil {
		t.Fatal("no error")
	}
	evs := h.proxy.Events(mark)
	if len(evs) != 4 {
		t.Fatalf("%d events: %+v", len(evs), evs)
	}
	if evs[0].Tag != "ERROR 22012" || evs[0].SQL != "SELECT 1/0" {
		t.Errorf("simple error event %+v", evs[0])
	}
	if evs[1].Tag != "ERROR 42P01" || evs[1].SQL != "SELECT * FROM missing_table WHERE x = $1" {
		t.Errorf("extended error event %+v", evs[1])
	}
	if evs[3].Tag != "ERROR 22012" || evs[3].TxStatus != 'E' || !evs[3].InTx {
		t.Errorf("error in a transaction %+v", evs[3])
	}
}

func TestAC1_6_CancelThroughProxy(t *testing.T) {
	h := newHarness(t, "", "")
	conn := h.connect(h.pxURL)
	mark := h.proxy.Mark()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := conn.Exec(ctx, "SELECT pg_sleep(10)")
	if err == nil {
		t.Fatal("pg_sleep(10) wasn't cancelled")
	}
	waitFor(t, 2*time.Second, "the cancelled statement's event", func() bool {
		for _, e := range h.proxy.Events(mark) {
			if e.Tag == "ERROR 57014" {
				return true
			}
		}
		return false
	})
	if el := time.Since(start); el > 2*time.Second {
		t.Fatalf("cancel took %v", el)
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code != "57014" {
		t.Fatalf("error %v, want SQLSTATE 57014", err)
	}
}

// TestAC1_7_HoldAndRelease holds one connection after its 2nd statement while
// another connection keeps running, then releases it.
func TestAC1_7_HoldAndRelease(t *testing.T) {
	h := newHarness(t, "", "")
	ctx := context.Background()
	a := h.connect(h.pxURL)
	b := h.connect(h.pxURL)
	var aPID uint32
	if err := a.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&aPID); err != nil {
		t.Fatal(err)
	}

	// Background traffic on b, marked as noise so it doesn't count.
	h.proxy.SetNoise([]string{"SELECT ? AS background"})
	stop := make(chan struct{})
	var bCount atomic.Int64
	var bg sync.WaitGroup
	bg.Add(1)
	go func() {
		defer bg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := b.Exec(ctx, "SELECT 42 AS background"); err != nil {
				t.Error(err)
				return
			}
			bCount.Add(1)
		}
	}()
	defer func() { close(stop); bg.Wait() }()

	// Hammer Held and Mark concurrently, for the race detector.
	pollStop := make(chan struct{})
	var poll sync.WaitGroup
	poll.Add(1)
	go func() {
		defer poll.Done()
		for {
			select {
			case <-pollStop:
				return
			default:
				h.proxy.Held()
				h.proxy.Events(h.proxy.Mark() - 1)
			}
		}
	}()
	defer func() { close(pollStop); poll.Wait() }()

	held := h.proxy.Hold(2)
	done := make(chan error, 1)
	go func() {
		for _, q := range []string{"begin", "SELECT 'one'", "SELECT 'two'", "commit"} {
			if _, err := a.Exec(ctx, q); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("connection a was never held")
	}
	info, ok := h.proxy.Held()
	if !ok || info.PID != aPID || info.Event.SQL != "SELECT 'one'" || info.Pipelined || !info.Event.InTx {
		t.Fatalf("Held() = %+v, %v; want a's PID %d after SELECT 'one'", info, ok, aPID)
	}
	before := bCount.Load()
	time.Sleep(200 * time.Millisecond)
	if bCount.Load()-before < 5 {
		t.Fatalf("connection b stalled while a was held (%d queries)", bCount.Load()-before)
	}
	for _, e := range h.proxy.Events(0) {
		if e.SQL == "SELECT 'two'" {
			t.Fatal("a ran its 3rd statement while held")
		}
	}
	select {
	case err := <-done:
		t.Fatalf("a finished while held: %v", err)
	default:
	}
	h.proxy.Release()
	h.proxy.Release() // idempotent
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a didn't finish after Release")
	}
	if _, ok := h.proxy.Held(); ok {
		t.Fatal("still held after Release")
	}
}

// TestAC1_8_PipelinedHoldMovesToNextBoundary holds after the first statement
// of a pgx batch: the next ReadyForQuery comes only after the whole batch.
func TestAC1_8_PipelinedHoldMovesToNextBoundary(t *testing.T) {
	h := newHarness(t, "", "")
	ctx := context.Background()
	a := h.connect(h.pxURL)

	t.Run("batch", func(t *testing.T) {
		held := h.proxy.Hold(1)
		defer h.proxy.Release()
		batch := &pgx.Batch{}
		batch.Queue("SELECT 1 AS a")
		batch.Queue("SELECT 2 AS b")
		batch.Queue("SELECT 3 AS c")
		if err := a.SendBatch(ctx, batch).Close(); err != nil {
			t.Fatal(err)
		}
		select {
		case <-held:
		case <-time.After(5 * time.Second):
			t.Fatal("never held")
		}
		info, _ := h.proxy.Held()
		if !info.Pipelined || info.Event.SQL != "SELECT 1 AS a" {
			t.Fatalf("Held() = %+v, want pipelined after SELECT 1 AS a", info)
		}
		next := make(chan error, 1)
		go func() {
			_, err := a.Exec(ctx, "SELECT 'after'")
			next <- err
		}()
		select {
		case err := <-next:
			t.Fatalf("next query ran while held: %v", err)
		case <-time.After(150 * time.Millisecond):
		}
		h.proxy.Release()
		if err := <-next; err != nil {
			t.Fatal(err)
		}
	})

	t.Run("sync per query", func(t *testing.T) {
		held := h.proxy.Hold(1)
		defer h.proxy.Release()
		pl := a.PgConn().StartPipeline(ctx)
		// Both Sync groups go out in one write, before any reply.
		pl.SendQueryParams("SELECT 'p1'", nil, nil, nil, nil)
		pl.SendPipelineSync()
		pl.SendQueryParams("SELECT 'p2'", nil, nil, nil, nil)
		pl.SendPipelineSync()
		if err := pl.Flush(); err != nil {
			t.Fatal(err)
		}
		results := make(chan error, 1)
		go func() {
			for {
				r, err := pl.GetResults()
				if err != nil {
					results <- err
					return
				}
				if r == nil {
					break
				}
				if rr, ok := r.(*pgconn.ResultReader); ok {
					if _, err := rr.Close(); err != nil {
						results <- err
						return
					}
				}
			}
			results <- pl.Close()
		}()
		select {
		case <-held:
		case <-time.After(5 * time.Second):
			t.Fatal("never held")
		}
		info, _ := h.proxy.Held()
		if !info.Pipelined || info.Event.SQL != "SELECT 'p1'" {
			t.Fatalf("Held() = %+v, want pipelined after SELECT 'p1'", info)
		}
		// The hold moved past p2's group: p2 completed before the hold.
		var sawP2 bool
		for _, e := range h.proxy.Events(0) {
			sawP2 = sawP2 || e.SQL == "SELECT 'p2'"
		}
		if !sawP2 {
			t.Fatalf("the hold didn't move to the boundary after the pipelined group: %+v", h.proxy.Events(0))
		}
		h.proxy.Release()
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	})
}
