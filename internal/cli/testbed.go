package cli

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/nahoomg/raceproof/internal/testbed"
)

// runTestbed serves the demo shop. It's hidden: the demo and the tests start
// the raceproof binary itself as the shop, so they need no second binary.
func runTestbed(e *env, args []string) error {
	fs := newFlags(e, "__testbed")
	addr := fs.String("addr", "127.0.0.1:18080", "listen address")
	dsn := fs.String("dsn", "", "database URL (default $RACEPROOF_TESTBED_DSN)")
	if _, err := parseFlags(fs, args); err != nil {
		return err
	}
	if *dsn == "" {
		*dsn = os.Getenv("RACEPROOF_TESTBED_DSN")
	}
	if *dsn == "" {
		return usageErr("__testbed needs --dsn or RACEPROOF_TESTBED_DSN")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := testbed.Serve(ctx, *addr, *dsn); err != nil {
		return envErr(err)
	}
	return nil
}
