// Package app starts and stops the user's app in its own process group,
// sends its HTTP requests, and runs reset commands. Together with pgtemp, it's
// the only package that starts processes.
package app

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// KillGrace is how long Stop waits after SIGTERM before SIGKILL (AC2.3).
const KillGrace = 5 * time.Second

var (
	hookMu     sync.Mutex
	startHooks []func(pgid int)
)

// AddStartHook registers a function called with the process group of every
// process this package starts. Tests use it to find orphans. It returns a
// function that removes the hook.
func AddStartHook(f func(pgid int)) func() {
	hookMu.Lock()
	defer hookMu.Unlock()
	startHooks = append(startHooks, f)
	idx := len(startHooks) - 1
	return func() {
		hookMu.Lock()
		defer hookMu.Unlock()
		startHooks[idx] = nil
	}
}

func notifyStart(pgid int) {
	hookMu.Lock()
	hooks := append([]func(int){}, startHooks...)
	hookMu.Unlock()
	for _, h := range hooks {
		if h != nil {
			h(pgid)
		}
	}
}

// Manager runs the user's app.
type Manager struct {
	Command      []string
	Dir          string
	Env          []string // the whole environment
	LogPath      string   // stdout and stderr, truncated at Start
	ReadyURL     string
	ReadyTimeout time.Duration
	Log          *slog.Logger

	mu      sync.Mutex
	cmd     *exec.Cmd
	pgid    int
	exited  chan struct{}
	exitErr error
	logFile *os.File
	stopped bool
}

// NotReadyError says the app didn't become ready. LogTail holds the last 20
// lines of its log.
type NotReadyError struct {
	Reason  string
	LogPath string
	LogTail string
}

func (e *NotReadyError) Error() string {
	msg := "the app " + e.Reason
	if e.LogTail != "" {
		msg += fmt.Sprintf("\nlast lines of %s:\n%s", e.LogPath, e.LogTail)
	} else {
		msg += fmt.Sprintf(" (%s is empty)", e.LogPath)
	}
	return msg
}

// Start starts the app in a new process group.
func (m *Manager) Start(context.Context) error {
	if len(m.Command) == 0 {
		return errors.New("app: empty command")
	}
	if m.Log == nil {
		m.Log = slog.New(slog.DiscardHandler)
	}
	f, err := os.OpenFile(m.LogPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // raceproof's own log path
	if err != nil {
		return fmt.Errorf("app log: %w", err)
	}
	// The app runs until Stop, not until a context ends.
	cmd := exec.Command(m.Command[0], m.Command[1:]...) //nolint:noctx // Stop ends it, by process group
	cmd.Dir = m.Dir
	cmd.Env = m.Env
	cmd.Stdout = f
	cmd.Stderr = f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = f.Close()
		return fmt.Errorf("start app %q: %w", strings.Join(m.Command, " "), err)
	}
	m.mu.Lock()
	m.cmd, m.pgid, m.logFile = cmd, cmd.Process.Pid, f
	m.exited = make(chan struct{})
	m.mu.Unlock()
	notifyStart(cmd.Process.Pid)
	m.Log.Debug("app: started", "pid", cmd.Process.Pid, "command", m.Command)
	go func() {
		err := cmd.Wait()
		m.mu.Lock()
		m.exitErr = err
		m.mu.Unlock()
		close(m.exited)
	}()
	return nil
}

// WaitReady polls ReadyURL every 100 ms until it returns a 2xx status. It
// fails if ReadyTimeout passes first or the app exits.
func (m *Manager) WaitReady(ctx context.Context) error {
	timeout := m.ReadyTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	client := &http.Client{Timeout: time.Second}
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.ReadyURL, http.NoBody)
		if err != nil {
			return fmt.Errorf("app.ready_url: %w", err)
		}
		if resp, err := client.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-m.exited:
			m.mu.Lock()
			err := m.exitErr
			m.mu.Unlock()
			reason := "exited before it was ready"
			if err != nil {
				reason += " (" + err.Error() + ")"
			}
			return m.notReady(reason)
		case <-deadline.C:
			return m.notReady(fmt.Sprintf("wasn't ready within %s: %s didn't return a 2xx status", timeout, m.ReadyURL))
		case <-tick.C:
		}
	}
}

func (m *Manager) notReady(reason string) error {
	return &NotReadyError{Reason: reason, LogPath: m.LogPath, LogTail: Tail(m.LogPath, 20)}
}

// Exited is closed when the app's main process exits.
func (m *Manager) Exited() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.exited
}

// Stop sends SIGTERM to the app's process group, then SIGKILL after
// KillGrace, and waits until no process of the group is alive. It's safe to
// call more than once, and before Start.
func (m *Manager) Stop() error {
	m.mu.Lock()
	if m.cmd == nil || m.stopped {
		m.mu.Unlock()
		return nil
	}
	m.stopped = true
	pgid, exited, f := m.pgid, m.exited, m.logFile
	m.mu.Unlock()
	defer func() { _ = f.Close() }()
	err := StopGroup(pgid, KillGrace)
	select {
	case <-exited:
	case <-time.After(KillGrace):
	}
	m.Log.Debug("app: stopped", "pgid", pgid)
	return err
}

// StopGroup sends SIGTERM to a process group, waits up to grace for it to
// end, then sends SIGKILL and waits for it to be gone.
func StopGroup(pgid int, grace time.Duration) error {
	if pgid <= 0 {
		return nil
	}
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	if waitGroupGone(pgid, grace) {
		return nil
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	if waitGroupGone(pgid, 5*time.Second) {
		return nil
	}
	return fmt.Errorf("app: processes %v of group %d survived SIGKILL", GroupAlive(pgid), pgid)
}

func waitGroupGone(pgid int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		if len(GroupAlive(pgid)) == 0 {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// GroupAlive returns the PIDs of the live (not zombie) processes in a process
// group, from /proc.
func GroupAlive(pgid int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		// Without /proc, ask the kernel about the group as a whole.
		if syscall.Kill(-pgid, 0) == nil {
			return []int{-pgid}
		}
		return nil
	}
	var out []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		// pid (comm) state ppid pgrp ...; comm can contain spaces and parens.
		s := string(b)
		i := strings.LastIndexByte(s, ')')
		if i < 0 {
			continue
		}
		fields := strings.Fields(s[i+1:])
		if len(fields) < 3 {
			continue
		}
		state, pgrp := fields[0], fields[2]
		if pgrp == strconv.Itoa(pgid) && state != "Z" && state != "X" {
			out = append(out, pid)
		}
	}
	return out
}

// Tail returns the last n lines of a file.
func Tail(path string, n int) string {
	f, err := os.Open(path) //nolint:gosec // raceproof's own log
	if err != nil {
		return ""
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > n {
			lines = lines[1:]
		}
	}
	return strings.Join(lines, "\n")
}

// RunCommand runs a reset command in its own process group, with a timeout,
// and returns an error with its output when it fails (AC4.5).
func RunCommand(ctx context.Context, argv []string, dir string, env []string, timeout time.Duration) error {
	if len(argv) == 0 {
		return errors.New("empty command")
	}
	var out strings.Builder
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:noctx // the group is killed on timeout below
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = &out
	cmd.Stderr = &out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A background child can hold the output pipe open; don't wait for it.
	cmd.WaitDelay = 500 * time.Millisecond
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("reset_command %q: %w", strings.Join(argv, " "), err)
	}
	pgid := cmd.Process.Pid
	notifyStart(pgid)
	done := make(chan struct{})
	var err error
	go func() {
		err = cmd.Wait()
		if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState.Success() {
			err = nil // the command succeeded; a leftover child kept its output open
		}
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		_ = StopGroup(pgid, time.Second)
		<-done
		return fmt.Errorf("reset_command %q timed out after %s", strings.Join(argv, " "), timeout)
	case <-ctx.Done():
		_ = StopGroup(pgid, time.Second)
		<-done
		return ctx.Err()
	}
	// The command's own children must not outlive it.
	_ = StopGroup(pgid, time.Second)
	if err != nil {
		return fmt.Errorf("reset_command %q failed: %w\n%s", strings.Join(argv, " "), err, lastLines(out.String(), 20))
	}
	return nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
