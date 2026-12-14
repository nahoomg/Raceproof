package cli

import (
	"errors"
	"fmt"
	"os"
)

// initTemplate is SPEC §4.3. Its password is a placeholder for a local
// throwaway database.
const initTemplate = /* #nosec G101 -- the template's placeholder local password */ `# raceproof configuration: https://github.com/nahoomg/raceproof
version = 1

[database]
# The real database, reached directly (not through the proxy). Use a disposable
# local database: raceproof truncates and restores its tables between runs.
url = "postgres://postgres:postgres@127.0.0.1:5432/app_test"
schemas = ["public"]

[app]
# raceproof starts your app with these settings and stops it at the end.
command = ["./bin/server"]
ready_url = "http://127.0.0.1:8080/healthz"
base_url = "http://127.0.0.1:8080"

[app.env]
# Point the app at the proxy instead of the database.
DATABASE_URL = "postgres://postgres:postgres@${RACEPROOF_PROXY_ADDR}/app_test?sslmode=disable"

[[endpoint]]
name = "redeem-gift-card"
method = "POST"
path = "/gift-cards/GIFT50/redeem"
headers = { "Content-Type" = "application/json" }
body = '{"amount_cents": 5000}'
`

const initFile = "raceproof.toml"

func runInit(e *env, args []string) error {
	fs := newFlags(e, "init")
	force := fs.Bool("force", false, "overwrite an existing raceproof.toml")
	rest, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usageErr("init takes no arguments")
	}
	if !*force {
		if _, err := os.Stat(initFile); err == nil {
			return usageErr("%s already exists; pass --force to overwrite it", initFile)
		} else if !errors.Is(err, os.ErrNotExist) {
			return &ExitError{Code: ExitEnv, Err: err}
		}
	}
	if err := os.WriteFile(initFile, []byte(initTemplate), 0o600); err != nil {
		return &ExitError{Code: ExitEnv, Err: err}
	}
	fmt.Fprintf(e.stdout, "wrote %s; edit the database, app and endpoints, then run `raceproof check`\n", initFile)
	return nil
}
