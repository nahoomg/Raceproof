package cli

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nahoomg/raceproof/internal/app"
	"github.com/nahoomg/raceproof/internal/apptest"
	"github.com/nahoomg/raceproof/internal/config"
	"github.com/nahoomg/raceproof/internal/pgtemp"
)

func TestMain(m *testing.M) {
	// Apps first: an app started by a re-executed CLI inherits its variable.
	if apptest.Run() {
		return
	}
	if os.Getenv("RACEPROOF_TEST_CLI") == "1" {
		os.Exit(Main(append([]string{"raceproof"}, os.Args[1:]...), os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

func inDir(t *testing.T, dir string) {
	t.Helper()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
}

func TestInitWritesTemplate(t *testing.T) {
	inDir(t, t.TempDir())
	code, out, errOut := run(t, "init")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "raceproof.toml") {
		t.Fatalf("stdout %q", out)
	}
	b, err := os.ReadFile("raceproof.toml")
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != initTemplate || !strings.Contains(string(b), "https://github.com/nahoomg/raceproof") {
		t.Fatal("the file isn't the template")
	}
	// The template parses (with the proxy address expanded).
	cfg, err := config.Load("raceproof.toml", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatalf("the template doesn't parse: %v", err)
	}
	if !strings.Contains(cfg.App.Env["DATABASE_URL"], "127.0.0.1:6544") {
		t.Fatalf("DATABASE_URL %q", cfg.App.Env["DATABASE_URL"])
	}
}

func TestInitRefusesOverwrite(t *testing.T) {
	inDir(t, t.TempDir())
	if err := os.WriteFile("raceproof.toml", []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := run(t, "init")
	if code != ExitUsage || !strings.Contains(errOut, "--force") {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if b, _ := os.ReadFile("raceproof.toml"); string(b) != "mine" {
		t.Fatal("init overwrote the file")
	}
	if code, _, _ := run(t, "init", "--force"); code != 0 {
		t.Fatalf("--force: exit %d", code)
	}
	if b, _ := os.ReadFile("raceproof.toml"); string(b) != initTemplate {
		t.Fatal("--force didn't overwrite")
	}
}

func writeFile(t *testing.T, dir, name, text string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestConfigErrorsExit2(t *testing.T) {
	dir := t.TempDir()
	base := `version = 1
[database]
url = "postgres://u@127.0.0.1/x"
[app]
command = ["x"]
ready_url = "http://127.0.0.1:1/"
base_url = "http://127.0.0.1:1"
[[endpoint]]
name = "a"
path = "/a"
`
	for name, text := range map[string]string{
		"unknown key":   base + "typo = 1\n",
		"wrong type":    strings.Replace(base, "version = 1", "version = true", 1),
		"undefined var": strings.Replace(base, `url = "postgres://u@127.0.0.1/x"`, `url = "${RACEPROOF_SURELY_UNSET}"`, 1),
		"listen":        strings.Replace(base, "[app]", "[proxy]\nlisten = \"0.0.0.0:6544\"\n[app]", 1),
	} {
		p := writeFile(t, dir, "c.toml", text)
		for _, cmd := range []string{"trace", "check"} {
			if cmd == "check" && !hasCommand("check") {
				continue
			}
			code, out, errOut := run(t, cmd, "--config", p)
			if code != ExitUsage || out != "" || errOut == "" {
				t.Errorf("%s, %s: exit %d, stdout %q, stderr %q", name, cmd, code, out, errOut)
			}
		}
	}
	if code, _, errOut := run(t, "trace", "--config", filepath.Join(dir, "missing.toml")); code != ExitUsage || !strings.Contains(errOut, "not found") {
		t.Errorf("missing config: exit %d, %q", code, errOut)
	}
}

func hasCommand(name string) bool {
	for _, c := range commands() {
		if c.name == name {
			return true
		}
	}
	return false
}

// appPIDs returns the live processes whose environment holds the given
// KEY=VALUE.
func appPIDs(marker string) []int {
	entries, _ := os.ReadDir("/proc")
	var out []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		env, err := os.ReadFile(filepath.Join("/proc", e.Name(), "environ"))
		if err != nil || !bytes.Contains(env, []byte(marker+"\x00")) {
			continue
		}
		stat, _ := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if i := bytes.LastIndexByte(stat, ')'); i > 0 && len(stat) > i+2 && (stat[i+2] == 'Z' || stat[i+2] == 'X') {
			continue
		}
		out = append(out, pid)
	}
	return out
}

// TestAC2_3_CleanupOnSIGINT interrupts `raceproof trace` while its app (which
// ignores SIGTERM and has a child) runs: raceproof stops the whole group.
func TestAC2_3_CleanupOnSIGINT(t *testing.T) {
	dsn := pgtemp.ForTest(t)
	ctx := context.Background()
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Exec(ctx, "CREATE TABLE items (id serial PRIMARY KEY, name text)")
	_ = c.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}
	self, _ := os.Executable()
	appAddr, proxyAddr := apptest.FreeAddr(t), apptest.FreeAddr(t)
	dir := t.TempDir()
	cfgPath := writeFile(t, dir, "raceproof.toml", fmt.Sprintf(`version = 1
[database]
url = %q
[proxy]
listen = %q
[app]
command = %s
ready_url = "http://%s/healthz"
base_url = "http://%s"
[app.env]
%s = "ignore-term"
%s = %q
[[endpoint]]
name = "a"
path = "/healthz"
`, dsn, proxyAddr, apptest.Quote(self), appAddr, appAddr, apptest.EnvApp, apptest.EnvAddr, appAddr))

	cmd := exec.Command(self, "trace", "--config", cfgPath) //nolint:noctx // the test signals it
	cmd.Env = apptest.Env("RACEPROOF_TEST_CLI=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	marker := apptest.EnvAddr + "=" + appAddr
	deadline := time.Now().Add(15 * time.Second)
	for {
		resp, err := http.Get("http://" + appAddr + "/healthz") //nolint:noctx // a quick probe
		if err == nil {
			_ = resp.Body.Close()
			if len(appPIDs(marker)) >= 2 {
				break
			}
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatalf("the app didn't start: %s", stderr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	before := appPIDs(marker)
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case werr := <-done:
		t.Logf("raceproof exited: %v", werr)
	case <-time.After(app.KillGrace + 10*time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("raceproof didn't exit after SIGINT")
	}
	if left := appPIDs(marker); len(left) != 0 {
		for _, p := range left {
			_ = syscall.Kill(p, syscall.SIGKILL)
		}
		t.Fatalf("processes %v (of %v) outlived raceproof", left, before)
	}
	if code := cmd.ProcessState.ExitCode(); code != ExitEnv || !strings.Contains(stderr.String(), "interrupted") {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
}
