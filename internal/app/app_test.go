package app_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nahoomg/raceproof/internal/app"
	"github.com/nahoomg/raceproof/internal/apptest"
)

func TestMain(m *testing.M) {
	if apptest.Run() {
		return
	}
	os.Exit(m.Run())
}

func manager(t *testing.T, mode string, timeout time.Duration) *app.Manager {
	t.Helper()
	addr := apptest.FreeAddr(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := &app.Manager{
		Command:      []string{self},
		Dir:          t.TempDir(),
		Env:          apptest.Env(apptest.EnvApp+"="+mode, apptest.EnvAddr+"="+addr),
		LogPath:      filepath.Join(t.TempDir(), "app.log"),
		ReadyURL:     "http://" + addr + "/healthz",
		ReadyTimeout: timeout,
	}
	t.Cleanup(func() { _ = m.Stop() })
	return m
}

func TestAC2_2_ReadyTimeoutShowsLog(t *testing.T) {
	apptest.NoOrphans(t)
	m := manager(t, "never-ready", 700*time.Millisecond)
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err := m.WaitReady(context.Background())
	var nr *app.NotReadyError
	if !errors.As(err, &nr) {
		t.Fatalf("WaitReady: %v, want NotReadyError", err)
	}
	if el := time.Since(start); el < 600*time.Millisecond || el > 3*time.Second {
		t.Fatalf("gave up after %v, want about 700ms", el)
	}
	lines := strings.Split(nr.LogTail, "\n")
	if len(lines) != 20 || lines[0] != "starting 6" || lines[19] != "starting 25" {
		t.Fatalf("log tail %q, want the last 20 lines", lines)
	}
	if !strings.Contains(err.Error(), "wasn't ready within 700ms") || !strings.Contains(err.Error(), "starting 25") {
		t.Fatalf("message %q", err)
	}
	// The log is truncated at each start.
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	m2 := app.Manager{Command: []string{"true"}, LogPath: m.LogPath, ReadyURL: m.ReadyURL, Env: os.Environ()}
	if err := m2.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-m2.Exited()
	_ = m2.Stop()
	if b, _ := os.ReadFile(m.LogPath); len(b) != 0 {
		t.Fatalf("log not truncated: %q", b)
	}
}

func TestAC2_2_AppExitBeforeReady(t *testing.T) {
	apptest.NoOrphans(t)
	m := manager(t, "exit-early", 10*time.Second)
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err := m.WaitReady(context.Background())
	var nr *app.NotReadyError
	if !errors.As(err, &nr) || !strings.Contains(nr.Reason, "exited") {
		t.Fatalf("WaitReady: %v, want an exit error", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("waited for the timeout instead of noticing the exit")
	}
	if !strings.Contains(nr.LogTail, "fatal: config is broken") || strings.Contains(nr.LogTail, "log line 10\n") {
		t.Fatalf("log tail %q", nr.LogTail)
	}
}

func TestAC2_3_ProcessGroupKilled(t *testing.T) {
	apptest.NoOrphans(t)
	m := manager(t, "ignore-term", 10*time.Second)
	var pgid int
	remove := app.AddStartHook(func(g int) { pgid = g })
	defer remove()
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := m.WaitReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Wait for the child to start.
	deadline := time.Now().Add(5 * time.Second)
	for len(app.GroupAlive(pgid)) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("the app's child didn't start: %v", app.GroupAlive(pgid))
		}
		time.Sleep(20 * time.Millisecond)
	}
	start := time.Now()
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el < app.KillGrace-time.Second {
		t.Fatalf("Stop took %v; SIGTERM was ignored, so it should wait %v before SIGKILL", el, app.KillGrace)
	}
	if alive := app.GroupAlive(pgid); len(alive) != 0 {
		t.Fatalf("processes %v survived Stop", alive)
	}
	if err := m.Stop(); err != nil {
		t.Fatal("second Stop:", err)
	}
}

func TestAC2_4_RequestBuilt(t *testing.T) {
	type seen struct {
		method, uri, ct, auth, body string
	}
	got := make(chan seen, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- seen{r.Method, r.URL.RequestURI(), r.Header.Get("Content-Type"), r.Header.Get("Authorization"), string(b)}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(strings.Repeat("x", 5000)))
	}))
	defer srv.Close()
	c := app.NewClient(srv.URL+"/", 2*time.Second)
	resp := c.Send(context.Background(), app.Request{
		Method:  "PUT",
		Path:    "/gift-cards/GIFT50/redeem?x=1",
		Headers: map[string]string{"Content-Type": "application/json", "Authorization": "Bearer t"},
		Body:    `{"amount_cents": 5000}`,
	})
	if resp.Err != nil || resp.Status != http.StatusCreated || len(resp.Body) != app.BodyLimit {
		t.Fatalf("response %d, %d body bytes, %v", resp.Status, len(resp.Body), resp.Err)
	}
	s := <-got
	if s.method != "PUT" || s.uri != "/gift-cards/GIFT50/redeem?x=1" || s.ct != "application/json" || s.auth != "Bearer t" || s.body != `{"amount_cents": 5000}` {
		t.Fatalf("server saw %+v", s)
	}

	// The default method is POST, and request_timeout applies.
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		select {
		case <-time.After(3 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer slow.Close()
	start := time.Now()
	resp = app.NewClient(slow.URL, 200*time.Millisecond).Send(context.Background(), app.Request{Path: "/"})
	if !resp.Timeout || resp.Status != 0 || time.Since(start) > 2*time.Second {
		t.Fatalf("timeout response %+v after %v", resp, time.Since(start))
	}
}

func TestAC4_5_ResetCommand(t *testing.T) {
	apptest.NoOrphans(t)
	ctx := context.Background()
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	if err := app.RunCommand(ctx, []string{"sh", "-c", "touch ran; (sleep 30 &)"}, dir, os.Environ(), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("the command didn't run in its directory")
	}
	err := app.RunCommand(ctx, []string{"sh", "-c", "echo restoring; echo oops >&2; exit 7"}, dir, os.Environ(), 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "exit status 7") || !strings.Contains(err.Error(), "oops") {
		t.Fatalf("failing command: %v", err)
	}
	start := time.Now()
	err = app.RunCommand(ctx, []string{"sh", "-c", "sleep 30"}, dir, os.Environ(), 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timed out") || time.Since(start) > 5*time.Second {
		t.Fatalf("slow command: %v after %v", err, time.Since(start))
	}
}
