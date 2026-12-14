// Command raceproof proves race conditions in web APIs backed by Postgres.
package main

import (
	"os"

	"github.com/nahoomg/raceproof/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args, os.Stdout, os.Stderr))
}
