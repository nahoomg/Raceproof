package cli

import (
	"fmt"
	"strings"
	"text/tabwriter"
)

func runTrace(e *env, args []string) error {
	fs := newFlags(e, "trace")
	var cf commonFlags
	cf.register(fs, true)
	fs.BoolVar(&cf.allowRemoteDB, "allow-remote-db", false, "allow a database host that isn't local")
	fs.IntVar(&cf.maxRows, "max-rows", 0, "raise the size guard's row limit")
	rest, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usageErr("trace takes no arguments")
	}
	cfg, err := loadConfig(cf.config)
	if err != nil {
		return err
	}
	if err := selectEndpoints(cfg, cf.endpoints); err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()
	log := newLogger(e.stderr, cf.verbose)
	s, err := openSession(ctx, e, cfg, &cf, log)
	if err != nil {
		return err
	}
	defer s.Close()
	noise, err := s.Calibrate(ctx)
	if err != nil {
		return sessionErr(ctx, err)
	}
	for _, n := range noise {
		log.Debug("noise statement", "sql", n)
	}
	for _, ep := range cfg.Endpoints {
		r1, _ := ep.Requests()
		tr, reason, err := s.Solo(ctx, r1)
		if err != nil {
			return sessionErr(ctx, err)
		}
		status := "no response"
		switch {
		case tr.Response.Timeout:
			status = "timed out"
		case tr.Response.Err != nil:
			status = "error: " + tr.Response.Err.Error()
		case tr.Response.Status != 0:
			status = fmt.Sprint(tr.Response.Status)
		}
		fmt.Fprintf(e.stdout, "%s: %s %s → %s\n", ep.Name, r1.Method, r1.Path, status)
		if reason != "" {
			fmt.Fprintf(e.stdout, "  skipped: %s\n", reason)
		}
		tw := tabwriter.NewWriter(e.stdout, 0, 0, 2, ' ', 0)
		for _, st := range tr.Statements {
			sql := st.Fingerprint
			if cf.showValues {
				sql = strings.Join(strings.Fields(st.SQL), " ")
			}
			tx := ""
			if st.InTx {
				tx = "tx"
			}
			fmt.Fprintf(tw, "  %d\t%s\t%s\t%s\n", st.N, sql, st.Tag, tx)
		}
		_ = tw.Flush()
		fmt.Fprintln(e.stdout)
	}
	return nil
}
