package explore

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nahoomg/raceproof/internal/apptest"
	"github.com/nahoomg/raceproof/internal/config"
	"github.com/nahoomg/raceproof/internal/pgtemp"
	"github.com/nahoomg/raceproof/internal/testbed"
)

func TestMain(m *testing.M) {
	if apptest.Run() {
		return
	}
	os.Exit(m.Run())
}

// TestbedEndpoints are the seven endpoints of SPEC §12.1, in order.
var testbedEndpoints = []struct{ name, path string }{
	{"redeem-naive", "/redeem/naive?code=GIFT50&amount=5000"},
	{"redeem-naive-simple", "/redeem/naive-simple?code=GIFT50&amount=5000"},
	{"redeem-locked", "/redeem/locked?code=GIFT50&amount=5000"},
	{"redeem-atomic", "/redeem/atomic?code=GIFT50&amount=5000"},
	{"redeem-autocommit", "/redeem/autocommit?code=GIFT50&amount=5000"},
	{"signup-naive", "/signup/naive?email=sam@example.com"},
	{"signup-unique", "/signup/unique?email=sam@example.com"},
}

// loadSQL runs sql on the database at dsn.
func loadSQL(t *testing.T, dsn, sql string) {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	if _, err := c.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
}

// proxyDSN is dsn with its host replaced by ${RACEPROOF_PROXY_ADDR}.
func proxyDSN(dsn string, extra string) string {
	u, _ := url.Parse(dsn)
	u.Host = "PROXYADDR"
	s := u.String()
	if extra != "" {
		if strings.Contains(s, "?") {
			s += "&" + extra
		} else {
			s += "?" + extra
		}
	}
	return strings.Replace(s, "PROXYADDR", "${RACEPROOF_PROXY_ADDR}", 1)
}

// appAddrPlaceholder, in an app.env value, becomes the app's address.
const appAddrPlaceholder = "APPADDR"

// appConfig writes a config for an app the test binary runs, with the given
// endpoints (TOML), and returns it parsed.
func appConfig(t *testing.T, dsn string, env map[string]string, endpoints string) *config.Config {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	appAddr := apptest.FreeAddr(t)
	proxyAddr := apptest.FreeAddr(t)
	var envLines []string
	for k, v := range env {
		v = strings.ReplaceAll(v, appAddrPlaceholder, appAddr)
		envLines = append(envLines, fmt.Sprintf("%s = %q", k, v))
	}
	envLines = append(envLines, fmt.Sprintf("%s = %q", apptest.EnvAddr, appAddr))
	text := fmt.Sprintf(`version = 1
[database]
url = %q
[proxy]
listen = %q
[app]
command = %s
ready_url = "http://%s/healthz"
base_url = "http://%s"
request_timeout = "3s"
[app.env]
%s
%s`, dsn, proxyAddr, apptest.Quote(self), appAddr, appAddr, strings.Join(envLines, "\n"), endpoints)
	dir := t.TempDir()
	path := filepath.Join(dir, "raceproof.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path, nil)
	if err != nil {
		t.Fatalf("config: %v\n%s", err, text)
	}
	return cfg
}

// testbedConfig is a config for the testbed shop on a fresh database.
func testbedConfig(t *testing.T) (*config.Config, string) {
	t.Helper()
	dsn := pgtemp.ForTest(t)
	loadSQL(t, dsn, testbed.Schema)
	var eps strings.Builder
	for _, e := range testbedEndpoints {
		fmt.Fprintf(&eps, "[[endpoint]]\nname = %q\npath = %q\n", e.name, e.path)
	}
	env := map[string]string{
		apptest.EnvTestbedAddr: appAddrPlaceholder,
		apptest.EnvTestbedDSN:  proxyDSN(dsn, "client_encoding=UTF8"),
	}
	return appConfig(t, dsn, env, eps.String()), dsn
}

func fastTiming() *Timing {
	tm := DefaultTiming()
	tm.IdleWindow = 300 * time.Millisecond
	return &tm
}

// open opens a session and closes it at cleanup.
func open(t *testing.T, cfg *config.Config, timing *Timing) *Session {
	t.Helper()
	apptest.NoOrphans(t)
	s, err := Open(context.Background(), cfg, Options{RunDir: t.TempDir(), Timing: timing})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}
