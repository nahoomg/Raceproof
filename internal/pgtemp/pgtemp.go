// Package pgtemp provides disposable Postgres servers: a temporary cluster
// started with initdb and pg_ctl for the demo, and ForTest, which gives each
// test its own database on a disposable server.
//
// pgtemp talks SQL only to the disposable servers it creates or is pointed at
// for tests, never to a user's database; that's dbstate's job.
package pgtemp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ErrRoot is returned when a cluster would be started as root, which initdb
// refuses.
var ErrRoot = errors.New("pgtemp: initdb refuses to run as root")

// ErrNoBinaries is returned when initdb and pg_ctl can't be found.
var ErrNoBinaries = errors.New("pgtemp: initdb and pg_ctl not found on PATH or in /usr/lib/postgresql/*/bin")

// Cluster is a running temporary Postgres cluster.
type Cluster struct {
	Dir  string // the data directory's parent; removed by Stop
	Port int
	// URL is a superuser URL for the postgres database, with trust auth.
	URL     string
	bin     string
	data    string
	stopped bool
}

// BinGlob is where FindBinaries looks after PATH. Tests change it.
var BinGlob = "/usr/lib/postgresql/*/bin"

// FindBinaries returns the directory that holds initdb and pg_ctl: PATH
// first, then the newest /usr/lib/postgresql/*/bin.
func FindBinaries() (string, error) {
	if p, err := exec.LookPath("initdb"); err == nil {
		dir := filepath.Dir(p)
		if _, err := os.Stat(filepath.Join(dir, "pg_ctl")); err == nil {
			return dir, nil
		}
	}
	dirs, _ := filepath.Glob(BinGlob)
	sort.Slice(dirs, func(i, j int) bool { return versionOf(dirs[i]) > versionOf(dirs[j]) })
	for _, d := range dirs {
		if isExec(filepath.Join(d, "initdb")) && isExec(filepath.Join(d, "pg_ctl")) {
			return d, nil
		}
	}
	return "", ErrNoBinaries
}

func versionOf(binDir string) int {
	v, _ := strconv.Atoi(filepath.Base(filepath.Dir(binDir)))
	return v
}

func isExec(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0
}

// FreePort returns a TCP port on 127.0.0.1 that was free a moment ago.
func FreePort() (int, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// Start creates and starts a temporary cluster with trust authentication,
// listening on 127.0.0.1 only.
func Start(ctx context.Context) (*Cluster, error) {
	if os.Geteuid() == 0 {
		return nil, ErrRoot
	}
	bin, err := FindBinaries()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "raceproof-pg-")
	if err != nil {
		return nil, err
	}
	c := &Cluster{Dir: dir, bin: bin, data: filepath.Join(dir, "data")}
	if err := c.start(ctx); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return c, nil
}

func (c *Cluster) start(ctx context.Context) error {
	if out, err := c.run(ctx, "initdb", "-D", c.data, "--encoding=UTF8", "--locale=C", "--auth=trust", "-U", "postgres"); err != nil {
		return fmt.Errorf("pgtemp: initdb: %w\n%s", err, tail(out))
	}
	var lastErr error
	for range 3 {
		port, err := FreePort()
		if err != nil {
			return err
		}
		opts := fmt.Sprintf("-c listen_addresses=127.0.0.1 -p %d -c unix_socket_directories='%s' -c fsync=off", port, c.Dir)
		out, err := c.run(ctx, "pg_ctl", "-D", c.data, "-o", opts, "-l", filepath.Join(c.Dir, "server.log"), "-w", "-t", "30", "start")
		if err == nil {
			c.Port = port
			c.URL = fmt.Sprintf("postgres://postgres@127.0.0.1:%d/postgres?sslmode=disable", port)
			return nil
		}
		logText, _ := os.ReadFile(filepath.Join(c.Dir, "server.log"))
		lastErr = fmt.Errorf("pgtemp: pg_ctl start: %w\n%s%s", err, tail(out), tail(logText))
		if !bytes.Contains(logText, []byte("in use")) {
			break
		}
	}
	return lastErr
}

func (c *Cluster) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(c.bin, name), args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	return cmd.CombinedOutput()
}

// Stop stops the cluster and removes its directory. It's safe to call twice.
func (c *Cluster) Stop() error {
	if c == nil || c.stopped {
		return nil
	}
	c.stopped = true
	out, err := c.run(context.Background(), "pg_ctl", "-D", c.data, "-m", "immediate", "-w", "stop")
	rmErr := os.RemoveAll(c.Dir)
	if err != nil {
		return fmt.Errorf("pgtemp: pg_ctl stop: %w\n%s", err, tail(out))
	}
	return rmErr
}

func tail(b []byte) string {
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	return strings.Join(lines, "\n")
}
