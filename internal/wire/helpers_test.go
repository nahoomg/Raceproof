package wire

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nahoomg/raceproof/internal/pgtemp"
)

// harness is a proxy in front of a fresh test database.
type harness struct {
	t      *testing.T
	proxy  *Proxy
	dbURL  string // direct
	pxURL  string // through the proxy
	server string // host:port of the real server
}

func testLogger() *slog.Logger {
	if os.Getenv("RACEPROOF_TEST_DEBUG") == "1" {
		return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	return nil
}

// newHarness starts a proxy in front of dbURL (or a fresh test database).
// upstream overrides the address the proxy dials.
func newHarness(t *testing.T, dbURL, upstream string) *harness {
	t.Helper()
	if dbURL == "" {
		dbURL = pgtemp.ForTest(t)
	}
	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	if upstream == "" {
		upstream = u.Host
	}
	p := New("tcp", upstream, testLogger())
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- p.Serve(ln) }()
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Errorf("close proxy: %v", err)
		}
		if err := <-served; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	pu := *u
	pu.Host = ln.Addr().String()
	return &harness{t: t, proxy: p, dbURL: dbURL, pxURL: pu.String(), server: u.Host}
}

// withParam returns raw with a query parameter set.
func withParam(raw, key, value string) string {
	u, _ := url.Parse(raw)
	q := u.Query()
	q.Set(key, value)
	u.RawQuery = q.Encode()
	return u.String()
}

func (h *harness) connect(dsn string) *pgx.Conn {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		h.t.Fatalf("connect %s: %v", dsn, err)
	}
	h.t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

// recorder is a TCP relay in front of the real server that records the bytes
// in each direction.
type recorder struct {
	ln       net.Listener
	mu       sync.Mutex
	toServer bytes.Buffer
	toClient bytes.Buffer
	wg       sync.WaitGroup
}

func newRecorder(t *testing.T, server string) *recorder {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &recorder{ln: ln}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			d := net.Dialer{}
			up, err := d.DialContext(context.Background(), "tcp", server)
			if err != nil {
				_ = c.Close()
				continue
			}
			r.wg.Add(2)
			go func() {
				defer r.wg.Done()
				_, _ = io.Copy(io.MultiWriter(up, lockedWriter{&r.mu, &r.toServer}), c)
				_ = up.Close()
			}()
			go func() {
				defer r.wg.Done()
				_, _ = io.Copy(io.MultiWriter(c, lockedWriter{&r.mu, &r.toClient}), up)
				_ = c.Close()
			}()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
	})
	return r
}

func (r *recorder) addr() string { return r.ln.Addr().String() }

func (r *recorder) bytes() (toServer, toClient []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return bytes.Clone(r.toServer.Bytes()), bytes.Clone(r.toClient.Bytes())
}

type lockedWriter struct {
	mu *sync.Mutex
	b  *bytes.Buffer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

// teeConn records what the client writes and reads.
type teeConn struct {
	net.Conn
	mu           *sync.Mutex
	wrote, readB *bytes.Buffer
}

func (c teeConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.mu.Lock()
	c.readB.Write(p[:n])
	c.mu.Unlock()
	return n, err
}

func (c teeConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.mu.Lock()
	c.wrote.Write(p[:n])
	c.mu.Unlock()
	return n, err
}

// waitFor polls cond until it's true or the timeout passes.
func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
