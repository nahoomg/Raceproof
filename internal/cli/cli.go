// Package cli parses raceproof's command line, runs its subcommands and turns
// their results into output and an exit code. It is the only package that
// writes to stdout or stderr.
package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"runtime"
	"runtime/debug"
	"strings"
)

// Set at build time with -ldflags "-X .../internal/cli.version=... -X .../internal/cli.commit=...".
var (
	version = "dev"
	commit  = ""
)

// Exit codes (SPEC §4.8).
const (
	ExitOK       = 0
	ExitFailed   = 1
	ExitUsage    = 2
	ExitEnv      = 3
	ExitInternal = 4
)

// ExitError is an error that carries the process exit code.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("exit %d", e.Code)
	}
	return e.Err.Error()
}

func (e *ExitError) Unwrap() error { return e.Err }

// usageErr builds an ExitError with the usage exit code.
func usageErr(format string, a ...any) error {
	return &ExitError{Code: ExitUsage, Err: fmt.Errorf(format, a...)}
}

// envErr turns err into an environment error (exit 3), unless it already
// carries an exit code.
func envErr(err error) error {
	if err == nil {
		return nil
	}
	var ee *ExitError
	if errors.As(err, &ee) {
		return err
	}
	return &ExitError{Code: ExitEnv, Err: err}
}

// env is what every subcommand gets.
type env struct {
	stdout, stderr io.Writer
}

type command struct {
	name   string
	usage  string
	hidden bool
	run    func(e *env, args []string) error
}

func commands() []command {
	return []command{
		{name: "check", usage: "check   [--config FILE] [--endpoint NAME ...]      look for races in each endpoint", run: runCheck},
		{name: "replay", usage: "replay  ID [--config FILE]                         run one interleaving again", run: runReplay},
		{name: "demo", usage: "demo    [--db URL] [--keep] [--json]               run the demo shop through raceproof", run: runDemo},
		{name: "trace", usage: "trace   [--config FILE] [--endpoint NAME ...]      print each endpoint's statements", run: runTrace},
		{name: "init", usage: "init    [--force]                                  write a raceproof.toml template", run: runInit},
		{name: "version", usage: "version                                            print the version", run: runVersion},
		{name: "__testbed", hidden: true, run: runTestbed},
	}
}

func printUsage(w io.Writer) {
	var b strings.Builder
	b.WriteString("usage: raceproof <command> [flags]\n\ncommands:\n")
	for _, c := range commands() {
		if !c.hidden {
			b.WriteString("  " + c.usage + "\n")
		}
	}
	_, _ = io.WriteString(w, b.String())
}

// Main runs raceproof with args (including the program name) and returns the
// process exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	e := &env{stdout: stdout, stderr: stderr}
	if len(args) < 2 {
		printUsage(stderr)
		return ExitUsage
	}
	name := args[1]
	if name == "-h" || name == "--help" || name == "help" {
		printUsage(stdout)
		return ExitOK
	}
	for _, c := range commands() {
		if c.name == name {
			return exitCode(e, c.run(e, args[2:]))
		}
	}
	fmt.Fprintf(stderr, "raceproof: unknown command %q\n\n", name)
	printUsage(stderr)
	return ExitUsage
}

func exitCode(e *env, err error) int {
	if err == nil {
		return ExitOK
	}
	if errors.Is(err, flag.ErrHelp) {
		return ExitOK
	}
	var ee *ExitError
	if errors.As(err, &ee) {
		if ee.Err != nil && !errors.Is(ee.Err, errSilent) {
			fmt.Fprintf(e.stderr, "raceproof: %v\n", ee.Err)
		}
		return ee.Code
	}
	fmt.Fprintf(e.stderr, "raceproof: %v\n", err)
	return ExitInternal
}

// errSilent marks an exit whose message was already printed.
var errSilent = errors.New("silent")

// newFlags returns a flag set that reports errors as usage errors.
func newFlags(e *env, name string) *flag.FlagSet {
	fs := flag.NewFlagSet("raceproof "+name, flag.ContinueOnError)
	fs.SetOutput(e.stderr)
	return fs
}

// parseFlags parses args, allowing flags and positional arguments to mix.
func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, &ExitError{Code: ExitUsage, Err: errSilent}
		}
		args = fs.Args()
		if len(args) == 0 {
			return positional, nil
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

func versionString() string {
	c := commit
	if c == "" {
		c = "none"
		if bi, ok := debug.ReadBuildInfo(); ok {
			settings := map[string]string{}
			for _, s := range bi.Settings {
				settings[s.Key] = s.Value
			}
			if rev := settings["vcs.revision"]; rev != "" {
				c = rev
				if len(c) > 7 {
					c = c[:7]
				}
				if settings["vcs.modified"] == "true" {
					c += "-dirty"
				}
			}
		}
	}
	return fmt.Sprintf("raceproof %s (%s, %s)", version, c, runtime.Version())
}

func runVersion(e *env, args []string) error {
	fs := newFlags(e, "version")
	rest, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usageErr("version takes no arguments")
	}
	fmt.Fprintln(e.stdout, versionString())
	return nil
}

// multiFlag collects a repeatable string flag.
type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }

// Set adds a value.
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}
