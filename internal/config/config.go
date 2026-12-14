// Package config reads raceproof.toml strictly: unknown keys and wrong types
// are errors, ${NAME} expands from the environment, and every value is
// checked before anything runs.
package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// DefaultListen is the proxy's default address.
const DefaultListen = "127.0.0.1:6544"

// Error is a configuration error; the CLI exits 2 on it.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func errorf(format string, a ...any) error { return &Error{Msg: fmt.Sprintf(format, a...)} }

// Duration is a Go duration written as a string, such as "10s".
type Duration struct{ time.Duration }

// UnmarshalText parses a Go duration.
func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return err
	}
	if v <= 0 {
		return fmt.Errorf("duration %q must be positive", string(b))
	}
	d.Duration = v
	return nil
}

// Config is a parsed raceproof.toml.
type Config struct {
	Version   int        `toml:"version"`
	Database  Database   `toml:"database"`
	Proxy     Proxy      `toml:"proxy"`
	App       App        `toml:"app"`
	Endpoints []Endpoint `toml:"endpoint"`
	Compare   Compare    `toml:"compare"`

	// Path is the config file; Dir is its directory.
	Path string `toml:"-"`
	Dir  string `toml:"-"`
}

// Database is the [database] table.
type Database struct {
	URL          string   `toml:"url"`
	Schemas      []string `toml:"schemas"`
	Reset        string   `toml:"reset"`
	ResetCommand []string `toml:"reset_command"`
}

// Proxy is the [proxy] table.
type Proxy struct {
	Listen string `toml:"listen"`
}

// App is the [app] table.
type App struct {
	Command        []string          `toml:"command"`
	Cwd            string            `toml:"cwd"`
	Env            map[string]string `toml:"env"`
	ReadyURL       string            `toml:"ready_url"`
	ReadyTimeout   Duration          `toml:"ready_timeout"`
	BaseURL        string            `toml:"base_url"`
	RequestTimeout Duration          `toml:"request_timeout"`
}

// Request is one HTTP request.
type Request struct {
	Method   string            `toml:"method"`
	Path     string            `toml:"path"`
	Headers  map[string]string `toml:"headers"`
	Body     string            `toml:"body"`
	BodyFile string            `toml:"body_file"`
}

// Endpoint is one [[endpoint]].
type Endpoint struct {
	Name     string            `toml:"name"`
	Method   string            `toml:"method"`
	Path     string            `toml:"path"`
	Headers  map[string]string `toml:"headers"`
	Body     string            `toml:"body"`
	BodyFile string            `toml:"body_file"`
	With     *Request          `toml:"with"`
}

// Request returns the endpoint's own request (request 1).
func (e Endpoint) Request() Request {
	return Request{Method: e.Method, Path: e.Path, Headers: e.Headers, Body: e.Body, BodyFile: e.BodyFile}
}

// Requests returns request 1 and request 2: the same request twice, or the
// endpoint's request and its `with` request (AC2.5).
func (e Endpoint) Requests() (Request, Request) {
	r1 := e.Request()
	if e.With != nil {
		return r1, *e.With
	}
	return r1, r1
}

// Compare is the [compare] table.
type Compare struct {
	IgnoreTables  []string `toml:"ignore_tables"`
	IgnoreColumns []string `toml:"ignore_columns"`
	ExactIDs      bool     `toml:"exact_ids"`
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// Load reads the file at path. lookup resolves ${NAME}; it defaults to
// os.LookupEnv. RACEPROOF_PROXY_ADDR always resolves to proxy.listen.
func Load(path string, lookup func(string) (string, bool)) (*Config, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the user's own config file
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errorf("config file %s not found (run `raceproof init` to write one)", path)
		}
		return nil, errorf("read %s: %v", path, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, errorf("%v", err)
	}
	return Parse(string(data), filepath.Dir(abs), abs, lookup)
}

// Parse parses a config's text. dir is the directory relative paths start
// from.
func Parse(text, dir, path string, lookup func(string) (string, bool)) (*Config, error) {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	var c Config
	md, err := toml.Decode(text, &c)
	if err != nil {
		return nil, errorf("%s: %v", displayPath(path), err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, len(undecoded))
		for i, k := range undecoded {
			keys[i] = k.String()
		}
		sort.Strings(keys)
		return nil, errorf("%s: unknown key %s", displayPath(path), strings.Join(keys, ", "))
	}
	if !md.IsDefined("version") {
		return nil, errorf("%s: version is required (version = 1)", displayPath(path))
	}
	c.Path, c.Dir = path, dir
	c.defaults()
	if err := c.expand(lookup); err != nil {
		return nil, err
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func displayPath(p string) string {
	if p == "" {
		return "config"
	}
	return p
}

func (c *Config) defaults() {
	if c.Database.Schemas == nil {
		c.Database.Schemas = []string{"public"}
	}
	if c.Database.Reset == "" {
		c.Database.Reset = "snapshot"
	}
	if c.Proxy.Listen == "" {
		c.Proxy.Listen = DefaultListen
	}
	if c.App.Cwd == "" {
		c.App.Cwd = "."
	}
	if c.App.ReadyTimeout.Duration == 0 {
		c.App.ReadyTimeout.Duration = 30 * time.Second
	}
	if c.App.RequestTimeout.Duration == 0 {
		c.App.RequestTimeout.Duration = 10 * time.Second
	}
	for i := range c.Endpoints {
		if c.Endpoints[i].Method == "" {
			c.Endpoints[i].Method = "POST"
		}
		if w := c.Endpoints[i].With; w != nil && w.Method == "" {
			w.Method = "POST"
		}
	}
}

var varRE = regexp.MustCompile(`\$\{([^}]*)\}`)

// expand replaces ${NAME} in every string except proxy.listen.
func (c *Config) expand(lookup func(string) (string, bool)) error {
	var firstErr error
	ex := func(key, s string) string {
		return varRE.ReplaceAllStringFunc(s, func(m string) string {
			name := m[2 : len(m)-1]
			if name == "RACEPROOF_PROXY_ADDR" {
				return c.Proxy.Listen
			}
			v, ok := lookup(name)
			if !ok && firstErr == nil {
				firstErr = errorf("%s: %s uses ${%s}, which isn't set in the environment", displayPath(c.Path), key, name)
			}
			return v
		})
	}
	exList := func(key string, l []string) {
		for i := range l {
			l[i] = ex(fmt.Sprintf("%s[%d]", key, i), l[i])
		}
	}
	exMap := func(key string, m map[string]string) {
		for k, v := range m {
			m[k] = ex(key+"."+k, v)
		}
	}
	c.Database.URL = ex("database.url", c.Database.URL)
	exList("database.schemas", c.Database.Schemas)
	c.Database.Reset = ex("database.reset", c.Database.Reset)
	exList("database.reset_command", c.Database.ResetCommand)
	exList("app.command", c.App.Command)
	c.App.Cwd = ex("app.cwd", c.App.Cwd)
	exMap("app.env", c.App.Env)
	c.App.ReadyURL = ex("app.ready_url", c.App.ReadyURL)
	c.App.BaseURL = ex("app.base_url", c.App.BaseURL)
	exRequest := func(key string, r *Request) {
		r.Method = ex(key+".method", r.Method)
		r.Path = ex(key+".path", r.Path)
		exMap(key+".headers", r.Headers)
		r.Body = ex(key+".body", r.Body)
		r.BodyFile = ex(key+".body_file", r.BodyFile)
	}
	for i := range c.Endpoints {
		e := &c.Endpoints[i]
		key := fmt.Sprintf("endpoint[%d]", i)
		e.Name = ex(key+".name", e.Name)
		r := e.Request()
		exRequest(key, &r)
		e.Method, e.Path, e.Headers, e.Body, e.BodyFile = r.Method, r.Path, r.Headers, r.Body, r.BodyFile
		if e.With != nil {
			exRequest(key+".with", e.With)
		}
	}
	exList("compare.ignore_tables", c.Compare.IgnoreTables)
	exList("compare.ignore_columns", c.Compare.IgnoreColumns)
	return firstErr
}

// CheckListen checks that addr is a loopback host:port (AC9.5).
func CheckListen(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return errorf("proxy.listen %q must be host:port", addr)
	}
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return errorf("proxy.listen %q must be a loopback address (127.0.0.1, ::1 or localhost): the proxy is plaintext and unauthenticated", addr)
	}
	return nil
}

func (c *Config) validate() error {
	p := displayPath(c.Path)
	if c.Version != 1 {
		return errorf("%s: version must be 1, not %d", p, c.Version)
	}
	if c.Database.URL == "" {
		return errorf("%s: database.url is required", p)
	}
	switch c.Database.Reset {
	case "snapshot":
	case "command":
		if len(c.Database.ResetCommand) == 0 {
			return errorf("%s: database.reset_command is required when database.reset = \"command\"", p)
		}
	default:
		return errorf("%s: database.reset must be \"snapshot\" or \"command\", not %q", p, c.Database.Reset)
	}
	if err := CheckListen(c.Proxy.Listen); err != nil {
		return err
	}
	if len(c.App.Command) == 0 || c.App.Command[0] == "" {
		return errorf("%s: app.command is required", p)
	}
	if c.App.ReadyURL == "" {
		return errorf("%s: app.ready_url is required", p)
	}
	if c.App.BaseURL == "" {
		return errorf("%s: app.base_url is required", p)
	}
	if len(c.Endpoints) == 0 {
		return errorf("%s: at least one [[endpoint]] is required", p)
	}
	seen := map[string]bool{}
	for i := range c.Endpoints {
		e := &c.Endpoints[i]
		if !nameRE.MatchString(e.Name) {
			return errorf("%s: endpoint[%d].name %q must use lowercase letters, digits and hyphens", p, i, e.Name)
		}
		if seen[e.Name] {
			return errorf("%s: endpoint name %q is used twice", p, e.Name)
		}
		seen[e.Name] = true
		r := e.Request()
		if err := c.checkRequest(fmt.Sprintf("endpoint %q", e.Name), &r); err != nil {
			return err
		}
		e.Body, e.BodyFile = r.Body, r.BodyFile
		if e.With != nil {
			if err := c.checkRequest(fmt.Sprintf("endpoint %q with", e.Name), e.With); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkRequest validates a request and reads its body_file into Body.
func (c *Config) checkRequest(what string, r *Request) error {
	p := displayPath(c.Path)
	if r.Path == "" {
		return errorf("%s: %s: path is required", p, what)
	}
	if r.Body != "" && r.BodyFile != "" {
		return errorf("%s: %s: set body or body_file, not both", p, what)
	}
	if r.BodyFile != "" {
		f := r.BodyFile
		if !filepath.IsAbs(f) {
			f = filepath.Join(c.Dir, f)
		}
		b, err := os.ReadFile(f) //nolint:gosec // a file the user's config names
		if err != nil {
			return errorf("%s: %s: body_file: %v", p, what, err)
		}
		r.Body = string(b)
	}
	return nil
}

// AppDir returns app.cwd resolved against the config's directory.
func (c *Config) AppDir() string {
	if filepath.IsAbs(c.App.Cwd) {
		return c.App.Cwd
	}
	return filepath.Join(c.Dir, c.App.Cwd)
}

// Endpoint returns the endpoint with the given name.
func (c *Config) Endpoint(name string) (Endpoint, bool) {
	for _, e := range c.Endpoints {
		if e.Name == name {
			return e, true
		}
	}
	return Endpoint{}, false
}
