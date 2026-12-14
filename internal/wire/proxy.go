// Package wire is raceproof's Postgres wire-protocol proxy. It relays every
// byte between the app and the server unchanged, records each completed SQL
// statement as an event, and can hold one connection at a statement boundary
// until it's released. It owns every socket between the app and Postgres.
package wire

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/nahoomg/raceproof/internal/sqltext"
)

// Startup codes (SPEC §6.1).
const (
	codeSSLRequest    = 80877103
	codeGSSENCRequest = 80877104
	codeCancelRequest = 80877102
	maxStartupLen     = 10000
)

// Event is one completed SQL statement.
type Event struct {
	Seq         int       // position in the proxy's event list
	At          time.Time // when the proxy saw the completion (monotonic)
	Conn        int       // connection ID, a counter
	PID         uint32    // backend PID from BackendKeyData
	SQL         string    // the statement's SQL text, as the client sent it
	Tag         string    // the command tag, or "ERROR <SQLSTATE>"
	Fingerprint string    // sqltext.Fingerprint(SQL)
	InTx        bool      // the next ReadyForQuery said T or E
	TxStatus    byte      // the status byte of the next ReadyForQuery, 0 until it arrives
}

// HeldInfo describes the held connection.
type HeldInfo struct {
	Conn      int
	PID       uint32
	Event     Event // the k-th counted statement
	Pipelined bool  // the hold moved past the boundary right after Event
}

// Proxy relays Postgres connections. Create one with New.
type Proxy struct {
	network, addr string // the real server
	log           *slog.Logger

	mu     sync.Mutex
	events []Event
	noise  map[string]bool
	conns  map[int]*conn
	nextID int

	armed     bool
	k, count  int
	pending   *conn
	pendEvent Event
	pendPipe  bool
	held      *conn
	heldInfo  HeldInfo
	heldCh    chan struct{}

	lnMu   sync.Mutex
	ln     net.Listener
	closed bool
	wg     sync.WaitGroup
}

// conn is the state of one relayed connection. Every field below the sockets
// is guarded by Proxy.mu.
type conn struct {
	id             int
	client, server net.Conn
	done           chan struct{} // closed when the connection ends

	pid     uint32
	stmts   map[string]string // prepared statement name → SQL
	portals map[string]string // portal name → SQL
	groups  []*group          // Query and Sync groups awaiting ReadyForQuery, oldest first
	sinceZ  []int             // events since the last ReadyForQuery
	syncs   int               // Query and Sync messages forwarded
	zs      int               // ReadyForQuery messages received after startup's
	started bool              // a message of the next Sync group was forwarded
	gate    chan struct{}     // set while held; closed by Release
}

// group is what one ReadyForQuery answers: a simple Query, or the extended
// messages up to and including a Sync.
type group struct {
	simple bool
	sql    string   // the simple Query's text
	execs  []string // SQL of the Executes not yet completed
	open   bool     // an extended group whose Sync hasn't been sent yet
}

// openGroup returns the extended group that new Executes join, creating it.
func (c *conn) openGroup() *group {
	if n := len(c.groups); n > 0 && c.groups[n-1].open {
		return c.groups[n-1]
	}
	g := &group{open: true}
	c.groups = append(c.groups, g)
	return g
}

// New returns a proxy that relays to the server at network and addr
// ("tcp" and "host:port", or "unix" and a socket path).
func New(network, addr string, log *slog.Logger) *Proxy {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Proxy{
		network: network,
		addr:    addr,
		log:     log,
		noise:   map[string]bool{},
		conns:   map[int]*conn{},
	}
}

// Serve accepts connections on ln until Close. It returns nil after Close.
func (p *Proxy) Serve(ln net.Listener) error {
	p.lnMu.Lock()
	if p.closed {
		p.lnMu.Unlock()
		_ = ln.Close()
		return nil
	}
	p.ln = ln
	p.wg.Add(1)
	p.lnMu.Unlock()
	defer p.wg.Done()
	for {
		c, err := ln.Accept()
		if err != nil {
			p.lnMu.Lock()
			closed := p.closed
			p.lnMu.Unlock()
			if closed {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return err
		}
		p.lnMu.Lock()
		if p.closed {
			p.lnMu.Unlock()
			_ = c.Close()
			return nil
		}
		p.wg.Add(1)
		p.lnMu.Unlock()
		go func() {
			defer p.wg.Done()
			p.handle(c)
		}()
	}
}

// Close stops accepting, closes every connection, releases any hold and
// waits for the relay goroutines to end.
func (p *Proxy) Close() error {
	p.lnMu.Lock()
	if p.closed {
		p.lnMu.Unlock()
		return nil
	}
	p.closed = true
	var err error
	if p.ln != nil {
		err = p.ln.Close()
	}
	p.lnMu.Unlock()
	p.Release()
	p.mu.Lock()
	for _, c := range p.conns {
		_ = c.client.Close()
		if c.server != nil {
			_ = c.server.Close()
		}
	}
	p.mu.Unlock()
	p.wg.Wait()
	return err
}

func (p *Proxy) dial() (net.Conn, error) {
	d := net.Dialer{Timeout: 10 * time.Second}
	return d.DialContext(context.Background(), p.network, p.addr)
}

// handle reads startup packets and then relays the connection.
func (p *Proxy) handle(client net.Conn) {
	defer client.Close()
	br := bufio.NewReaderSize(client, 32<<10)
	for {
		var lenBuf [4]byte
		if _, err := io.ReadFull(br, lenBuf[:]); err != nil {
			return
		}
		n := binary.BigEndian.Uint32(lenBuf[:])
		if n < 8 || n > maxStartupLen {
			p.log.Debug("wire: bad startup packet length", "len", n)
			return
		}
		pkt := make([]byte, n)
		copy(pkt, lenBuf[:])
		if _, err := io.ReadFull(br, pkt[4:]); err != nil {
			return
		}
		switch code := binary.BigEndian.Uint32(pkt[4:8]); code {
		case codeSSLRequest, codeGSSENCRequest:
			if _, err := client.Write([]byte{'N'}); err != nil {
				return
			}
		case codeCancelRequest:
			up, err := p.dial()
			if err != nil {
				p.log.Debug("wire: cancel: dial server", "err", err)
				return
			}
			_, _ = up.Write(pkt)
			// Wait for the server to close the connection, so the cancel has been
			// read before the client goes on.
			_ = up.SetReadDeadline(time.Now().Add(5 * time.Second))
			_, _ = io.Copy(io.Discard, up)
			_ = up.Close()
			return
		default:
			up, err := p.dial()
			if err != nil {
				p.log.Warn("wire: dial server", "err", err)
				return
			}
			if _, err := up.Write(pkt); err != nil {
				_ = up.Close()
				return
			}
			p.relay(client, br, up)
			return
		}
	}
}

func (p *Proxy) relay(client net.Conn, clientR *bufio.Reader, server net.Conn) {
	c := &conn{
		client:  client,
		server:  server,
		done:    make(chan struct{}),
		stmts:   map[string]string{},
		portals: map[string]string{},
		zs:      -1, // the ReadyForQuery that ends startup answers no Sync
	}
	p.mu.Lock()
	p.nextID++
	c.id = p.nextID
	p.conns[c.id] = c
	p.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		p.serverToClient(c)
		_ = client.Close()
		_ = server.Close()
	}()
	p.clientToServer(c, clientR)
	close(c.done)
	_ = server.Close()
	_ = client.Close()
	wg.Wait()

	p.mu.Lock()
	delete(p.conns, c.id)
	if p.pending == c {
		p.pending = nil
	}
	p.mu.Unlock()
}

func decodeClient(t byte) bool {
	switch t {
	case 'Q', 'P', 'B', 'E', 'C', 'S', 'X':
		return true
	}
	return false
}

func decodeServer(t byte) bool {
	switch t {
	case 'K', 'C', 'E', 'Z', 'I', 's':
		return true
	}
	return false
}

func (p *Proxy) clientToServer(c *conn, r *bufio.Reader) {
	w := bufio.NewWriterSize(c.server, 32<<10)
	for {
		m, err := readMessage(r, decodeClient)
		if err != nil {
			_ = w.Flush()
			return
		}
		// Wait while this connection is held. The gate is read under the lock
		// and waited on outside it.
		for {
			p.mu.Lock()
			gate := c.gate
			p.mu.Unlock()
			if gate == nil {
				break
			}
			if err := w.Flush(); err != nil {
				return
			}
			select {
			case <-gate:
			case <-c.done:
				return
			}
		}
		p.observeClient(c, m)
		if err := writeMessage(w, r, m); err != nil {
			return
		}
		if r.Buffered() == 0 {
			if err := w.Flush(); err != nil {
				return
			}
		}
	}
}

func (p *Proxy) serverToClient(c *conn) {
	r := bufio.NewReaderSize(c.server, 32<<10)
	w := bufio.NewWriterSize(c.client, 32<<10)
	for {
		m, err := readMessage(r, decodeServer)
		if err != nil {
			_ = w.Flush()
			return
		}
		p.observeServer(c, m)
		if err := writeMessage(w, r, m); err != nil {
			return
		}
		if r.Buffered() == 0 {
			if err := w.Flush(); err != nil {
				return
			}
		}
	}
}

// observeClient updates the connection's state before m is forwarded.
func (p *Proxy) observeClient(c *conn, m message) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch m.Type {
	case 'Q':
		sql := "<query too large to record>"
		if m.Payload != nil {
			sql, _ = cstring(m.Payload)
		}
		c.groups = append(c.groups, &group{simple: true, sql: sql})
		c.syncs++
		c.started = false
		return
	case 'S':
		c.openGroup().open = false
		c.syncs++
		c.started = false
		return
	case 'P':
		if m.Payload != nil {
			name, rest := cstring(m.Payload)
			sql, _ := cstring(rest)
			c.stmts[name] = sql
		}
	case 'B':
		if m.Payload != nil {
			portal, rest := cstring(m.Payload)
			stmt, _ := cstring(rest)
			c.portals[portal] = c.stmts[stmt]
		}
	case 'E':
		sql := ""
		if m.Payload != nil {
			portal, _ := cstring(m.Payload)
			sql = c.portals[portal]
		}
		g := c.openGroup()
		g.execs = append(g.execs, sql)
	case 'C':
		if len(m.Payload) > 0 {
			name, _ := cstring(m.Payload[1:])
			switch m.Payload[0] {
			case 'S':
				delete(c.stmts, name)
			case 'P':
				delete(c.portals, name)
			}
		}
	case 'X', 'd', 'c', 'f':
		// Terminate, and COPY data belonging to the current Query or Sync group.
		return
	}
	c.started = true
}

// observeServer updates the connection's state, emits statement events and
// starts a hold before m is forwarded.
func (p *Proxy) observeServer(c *conn, m message) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch m.Type {
	case 'K':
		if len(m.Payload) >= 4 {
			c.pid = binary.BigEndian.Uint32(m.Payload[:4])
		}
	case 'C':
		tag := ""
		if m.Payload != nil {
			tag, _ = cstring(m.Payload)
		}
		if sql, ok := c.complete(); ok {
			p.emit(c, sql, tag)
		}
	case 'E':
		if sql, ok := c.complete(); ok {
			p.emit(c, sql, "ERROR "+errorSQLState(m.Payload))
		}
	case 'I', 's':
		if len(c.groups) > 0 && !c.groups[0].simple && len(c.groups[0].execs) > 0 {
			c.groups[0].execs = c.groups[0].execs[1:]
		}
	case 'Z':
		var status byte
		if len(m.Payload) > 0 {
			status = m.Payload[0]
		}
		for _, i := range c.sinceZ {
			p.events[i].TxStatus = status
			p.events[i].InTx = status == 'T' || status == 'E'
		}
		if p.pending == c && len(c.sinceZ) > 0 {
			p.pendEvent.TxStatus = status
			p.pendEvent.InTx = status == 'T' || status == 'E'
		}
		c.sinceZ = c.sinceZ[:0]
		if len(c.groups) > 0 {
			c.groups = c.groups[1:]
		}
		c.zs++
		if c.zs == 0 {
			c.started = false // authentication messages
		}
		if p.pending == c {
			if c.syncs > c.zs || c.started {
				// The client already sent its next message, so holding here
				// can't stop it. Hold at the following ReadyForQuery.
				p.pendPipe = true
				return
			}
			p.held = c
			p.pending = nil
			c.gate = make(chan struct{})
			p.heldInfo = HeldInfo{Conn: c.id, PID: c.pid, Event: p.pendEvent, Pipelined: p.pendPipe}
			p.log.Debug("wire: held", "conn", c.id, "pid", c.pid, "sql", p.pendEvent.SQL, "pipelined", p.pendPipe)
			if p.heldCh != nil {
				close(p.heldCh)
				p.heldCh = nil
			}
		}
	}
}

// complete returns the SQL of the statement that just completed: the oldest
// group's simple Query, or its oldest Execute.
func (c *conn) complete() (string, bool) {
	if len(c.groups) == 0 {
		return "", false
	}
	g := c.groups[0]
	if g.simple {
		return g.sql, true
	}
	if len(g.execs) > 0 {
		sql := g.execs[0]
		g.execs = g.execs[1:]
		return sql, true
	}
	return "", false
}

// emit records an event and advances an armed hold. p.mu is held.
func (p *Proxy) emit(c *conn, sql, tag string) {
	ev := Event{
		Seq:         len(p.events),
		At:          time.Now(),
		Conn:        c.id,
		PID:         c.pid,
		SQL:         sql,
		Tag:         tag,
		Fingerprint: sqltext.Fingerprint(sql),
	}
	p.events = append(p.events, ev)
	c.sinceZ = append(c.sinceZ, ev.Seq)
	if p.pending == c {
		// Another statement completed before the boundary: the hold lands
		// later than right after the k-th statement.
		p.pendPipe = true
	}
	if !p.armed || p.pending != nil || p.held != nil || p.noise[ev.Fingerprint] {
		return
	}
	p.count++
	if p.count == p.k {
		p.pending = c
		p.pendEvent = ev
		p.pendPipe = c.started || c.syncs > c.zs+1
	}
}

// Mark returns the current number of events, for Events.
func (p *Proxy) Mark() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.events)
}

// Events returns copies of the events recorded since mark.
func (p *Proxy) Events(since int) []Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	if since < 0 {
		since = 0
	}
	if since >= len(p.events) {
		return nil
	}
	out := make([]Event, len(p.events)-since)
	copy(out, p.events[since:])
	return out
}

// SetNoise replaces the set of noise fingerprints. Noise statements don't
// count towards a hold.
func (p *Proxy) SetNoise(fingerprints []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.noise = make(map[string]bool, len(fingerprints))
	for _, f := range fingerprints {
		p.noise[f] = true
	}
}

// Hold arms the proxy to hold the connection that completes the k-th
// non-noise statement from now, at its next ReadyForQuery. The returned
// channel is closed once a connection is held. Any earlier hold is released
// first.
func (p *Proxy) Hold(k int) <-chan struct{} {
	p.Release()
	p.mu.Lock()
	defer p.mu.Unlock()
	if k < 1 {
		k = 1
	}
	p.armed = true
	p.k = k
	p.count = 0
	ch := make(chan struct{})
	p.heldCh = ch
	return ch
}

// Release lets a held connection continue and disarms the proxy. It's
// idempotent.
func (p *Proxy) Release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.held != nil && p.held.gate != nil {
		close(p.held.gate)
		p.held.gate = nil
		p.log.Debug("wire: released", "conn", p.held.id)
	}
	p.held = nil
	p.pending = nil
	p.pendPipe = false
	p.armed = false
	p.count = 0
	p.heldInfo = HeldInfo{}
	p.heldCh = nil
}

// Held reports the held connection, if any.
func (p *Proxy) Held() (HeldInfo, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.held == nil {
		return HeldInfo{}, false
	}
	return p.heldInfo, true
}

// String describes the proxy's upstream, for logs.
func (p *Proxy) String() string { return fmt.Sprintf("wire.Proxy(%s %s)", p.network, p.addr) }
