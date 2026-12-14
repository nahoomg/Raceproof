package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const minimal = `
version = 1
[database]
url = "postgres://postgres:postgres@127.0.0.1:55432/app"
[app]
command = ["./server"]
ready_url = "http://127.0.0.1:8080/healthz"
base_url = "http://127.0.0.1:8080"
[[endpoint]]
name = "redeem"
path = "/redeem"
`

func noEnv(string) (string, bool) { return "", false }

func parse(t *testing.T, text string, lookup func(string) (string, bool)) (*Config, error) {
	t.Helper()
	return Parse(text, t.TempDir(), "raceproof.toml", lookup)
}

func wantErr(t *testing.T, err error, parts ...string) {
	t.Helper()
	var ce *Error
	if !errors.As(err, &ce) {
		t.Fatalf("error %v, want a *config.Error", err)
	}
	for _, p := range parts {
		if !strings.Contains(ce.Msg, p) {
			t.Fatalf("error %q doesn't mention %q", ce.Msg, p)
		}
	}
}

func TestDefaults(t *testing.T) {
	c, err := parse(t, minimal, noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if c.Proxy.Listen != "127.0.0.1:6544" || c.Database.Reset != "snapshot" || c.Database.Schemas[0] != "public" ||
		c.App.ReadyTimeout.Duration != 30*time.Second || c.App.RequestTimeout.Duration != 10*time.Second ||
		c.Endpoints[0].Method != "POST" || c.App.Cwd != "." {
		t.Fatalf("defaults: %+v", c)
	}
}

func TestAC2_1_UnknownKeyExits2(t *testing.T) {
	_, err := parse(t, minimal+"\n[compare]\nignore_colums = [\"x\"]\n", noEnv)
	wantErr(t, err, "unknown key", "compare.ignore_colums")
	_, err = parse(t, strings.Replace(minimal, `path = "/redeem"`, "path = \"/redeem\"\n[endpoint.with]\npath = \"/x\"\nbogus = 1", 1), noEnv)
	wantErr(t, err, "endpoint.with.bogus")
	_, err = parse(t, strings.Replace(minimal, "version = 1", "", 1), noEnv)
	wantErr(t, err, "version")
	_, err = parse(t, strings.Replace(minimal, "version = 1", "version = 2", 1), noEnv)
	wantErr(t, err, "version must be 1")
}

func TestAC2_1_WrongTypeExits2(t *testing.T) {
	_, err := parse(t, strings.Replace(minimal, "version = 1", `version = "1"`, 1), noEnv)
	wantErr(t, err, "version")
	_, err = parse(t, strings.Replace(minimal, `command = ["./server"]`, `command = "./server"`, 1), noEnv)
	wantErr(t, err, "command")
	_, err = parse(t, minimal+"[app]\n", noEnv)
	wantErr(t, err)
	_, err = parse(t, strings.Replace(minimal, "[app]", "[app]\nready_timeout = \"soon\"", 1), noEnv)
	wantErr(t, err, "ready_timeout")
}

func TestAC2_1_UndefinedVariableExits2(t *testing.T) {
	text := strings.Replace(minimal, `url = "postgres://postgres:postgres@127.0.0.1:55432/app"`, `url = "${RP_TEST_DB_URL}"`, 1)
	_, err := parse(t, text, noEnv)
	wantErr(t, err, "RP_TEST_DB_URL", "database.url")
	c, err := parse(t, text, func(n string) (string, bool) {
		if n == "RP_TEST_DB_URL" {
			return "postgres://u@127.0.0.1/x", true
		}
		return "", false
	})
	if err != nil || c.Database.URL != "postgres://u@127.0.0.1/x" {
		t.Fatalf("%v %+v", err, c)
	}
}

func TestAC2_1_ProxyAddrExpands(t *testing.T) {
	text := strings.Replace(minimal, "[app]", `[proxy]
listen = "127.0.0.1:7777"
[app]
env = { DATABASE_URL = "postgres://u@${RACEPROOF_PROXY_ADDR}/app", OTHER = "${HOME_X}" }`, 1)
	c, err := parse(t, text, func(n string) (string, bool) {
		if n == "HOME_X" {
			return "h", true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.App.Env["DATABASE_URL"]; got != "postgres://u@127.0.0.1:7777/app" {
		t.Fatalf("DATABASE_URL = %q", got)
	}
	if c.App.Env["OTHER"] != "h" {
		t.Fatal(c.App.Env)
	}
	// proxy.listen itself isn't expanded.
	_, err = parse(t, strings.Replace(minimal, "[app]", "[proxy]\nlisten = \"${X}\"\n[app]", 1), func(string) (string, bool) { return "127.0.0.1:1", true })
	wantErr(t, err, "proxy.listen")
}

func TestAC9_5_ProxyListenLoopbackOnly(t *testing.T) {
	for _, bad := range []string{"0.0.0.0:6544", "10.1.2.3:6544", ":6544", "6544", "example.com:6544"} {
		_, err := parse(t, strings.Replace(minimal, "[app]", "[proxy]\nlisten = \""+bad+"\"\n[app]", 1), noEnv)
		wantErr(t, err, "proxy.listen")
	}
	for _, good := range []string{"127.0.0.1:6544", "[::1]:6544", "localhost:6544", "127.0.0.2:1"} {
		if _, err := parse(t, strings.Replace(minimal, "[app]", "[proxy]\nlisten = \""+good+"\"\n[app]", 1), noEnv); err != nil {
			t.Fatalf("%s: %v", good, err)
		}
	}
}

func TestValidation(t *testing.T) {
	cases := map[string]string{
		"reset_command is required": strings.Replace(minimal, "[app]", "reset = \"command\"\n[app]", 1),
		"must be \"snapshot\"":      strings.Replace(minimal, "[app]", "reset = \"wipe\"\n[app]", 1),
		"lowercase":                 strings.Replace(minimal, `name = "redeem"`, `name = "Redeem"`, 1),
		"used twice":                minimal + "[[endpoint]]\nname = \"redeem\"\npath = \"/x\"\n",
		"not both":                  strings.Replace(minimal, `path = "/redeem"`, "path = \"/redeem\"\nbody = \"x\"\nbody_file = \"b.json\"", 1),
		"at least one [[endpoint]]": strings.Split(minimal, "[[endpoint]]")[0],
		"database.url is required":  strings.Replace(minimal, `url = "postgres://postgres:postgres@127.0.0.1:55432/app"`, "", 1),
		"app.ready_url is required": strings.Replace(minimal, `ready_url = "http://127.0.0.1:8080/healthz"`, "", 1),
		"body_file":                 strings.Replace(minimal, `path = "/redeem"`, "path = \"/redeem\"\nbody_file = \"missing.json\"", 1),
	}
	for want, text := range cases {
		_, err := parse(t, text, noEnv)
		wantErr(t, err, want)
	}
}

func TestBodyFileAndWith(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "b.json"), []byte(`{"a":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(minimal, `path = "/redeem"`, "path = \"/redeem\"\nbody_file = \"b.json\"\n[endpoint.with]\nmethod = \"GET\"\npath = \"/other\"", 1)
	c, err := Parse(text, dir, filepath.Join(dir, "raceproof.toml"), noEnv)
	if err != nil {
		t.Fatal(err)
	}
	r1, r2 := c.Endpoints[0].Requests()
	if r1.Body != `{"a":1}` || r1.Path != "/redeem" || r2.Method != "GET" || r2.Path != "/other" {
		t.Fatalf("requests %+v %+v", r1, r2)
	}
}
