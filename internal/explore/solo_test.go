package explore

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/nahoomg/raceproof/internal/apptest"
	"github.com/nahoomg/raceproof/internal/config"
	"github.com/nahoomg/raceproof/internal/pgtemp"
)

const itemsSchema = "CREATE TABLE items (id serial PRIMARY KEY, name text NOT NULL)"

func pollerConfig(t *testing.T) *config.Config {
	t.Helper()
	dsn := pgtemp.ForTest(t)
	loadSQL(t, dsn, itemsSchema)
	return appConfig(t, dsn, map[string]string{
		apptest.EnvApp: "poller",
		apptest.EnvDSN: proxyDSN(dsn, ""),
	}, `
[[endpoint]]
name = "do"
path = "/do"
[[endpoint]]
name = "fail"
path = "/fail"
[[endpoint]]
name = "slow"
path = "/slow"
[[endpoint]]
name = "nothing"
path = "/nothing"
`)
}

// TestAC3_1_IdleNoiseExcluded runs an app that polls the database every
// 200 ms: the poll is noise, and the trace holds only the request's INSERT.
func TestAC3_1_IdleNoiseExcluded(t *testing.T) {
	cfg := pollerConfig(t)
	s := open(t, cfg, nil) // the real 2-second idle window
	if s.Timing.IdleWindow.Seconds() != 2 {
		t.Fatalf("idle window %v, want 2s", s.Timing.IdleWindow)
	}
	noise, err := s.Calibrate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(noise, []string{"SELECT ? AS job_poll"}) {
		t.Fatalf("noise %q, want the poll", noise)
	}
	tr, reason, err := s.Solo(context.Background(), cfg.Endpoints[0].Request())
	if err != nil || reason != "" {
		t.Fatalf("solo: %v %q", err, reason)
	}
	if len(tr.Statements) != 1 || tr.Statements[0].Fingerprint != "INSERT INTO items (name) VALUES ($1)" || tr.Statements[0].N != 1 {
		t.Fatalf("trace %+v, want only the INSERT", tr.Statements)
	}
}

func TestAC3_2_TraceTestbed(t *testing.T) {
	cfg, _ := testbedConfig(t)
	s := open(t, cfg, fastTiming())
	if _, err := s.Calibrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	const (
		sel    = "SELECT balance_cents FROM gift_cards WHERE code = $1"
		upd    = "UPDATE gift_cards SET balance_cents = $1 WHERE code = $2"
		ins    = "INSERT INTO orders (card_code, amount_cents) VALUES ($1, $2)"
		selLit = "SELECT balance_cents FROM gift_cards WHERE code = ?"
		updLit = "UPDATE gift_cards SET balance_cents = ? WHERE code = ?"
		// pgx pads inlined values with spaces: VALUES ( 'GIFT50' , '5000' ).
		insLit = "INSERT INTO orders (card_code, amount_cents) VALUES ( ? , ? )"
	)
	want := map[string][]string{
		"redeem-naive":        {"begin", sel, upd, ins, "commit"},
		"redeem-naive-simple": {"begin", selLit, updLit, insLit, "commit"},
		"redeem-locked":       {"begin", sel + " FOR UPDATE", upd, ins, "commit"},
		"redeem-atomic":       {"begin", "UPDATE gift_cards SET balance_cents = balance_cents - $1 WHERE code = $2 AND balance_cents >= $1", ins, "commit"},
		"redeem-autocommit":   {sel, upd, ins},
		"signup-naive":        {"begin", "SELECT count(*) FROM users WHERE email = $1", "INSERT INTO users (email) VALUES ($1)", "commit"},
		"signup-unique":       {"begin", "SELECT count(*) FROM users_unique WHERE email = $1", "INSERT INTO users_unique (email) VALUES ($1)", "commit"},
	}
	for _, ep := range cfg.Endpoints {
		tr, reason, err := s.Solo(context.Background(), ep.Request())
		if err != nil || reason != "" || tr.Response.Status != 200 {
			t.Fatalf("%s: %v %q status %d", ep.Name, err, reason, tr.Response.Status)
		}
		var got []string
		for _, st := range tr.Statements {
			got = append(got, st.Fingerprint)
		}
		if !reflect.DeepEqual(got, want[ep.Name]) {
			t.Errorf("%s trace:\n got  %q\n want %q", ep.Name, got, want[ep.Name])
		}
		// In a transaction, every statement but commit is inside it.
		if ep.Name == "redeem-naive" {
			for i, st := range tr.Statements {
				if st.InTx != (i < 4) {
					t.Errorf("redeem-naive statement %d in_tx = %v", st.N, st.InTx)
				}
			}
		}
		if ep.Name == "redeem-autocommit" {
			for _, st := range tr.Statements {
				if st.InTx {
					t.Errorf("redeem-autocommit statement %d is in a transaction", st.N)
				}
			}
		}
		if ep.Name == "redeem-naive-simple" && strings.Join(strings.Fields(tr.Statements[1].SQL), " ") != "SELECT balance_cents FROM gift_cards WHERE code = 'GIFT50'" {
			t.Errorf("simple-protocol SQL %q: the values should be inlined", tr.Statements[1].SQL)
		}
	}
}

func TestAC3_3_SkipReasons(t *testing.T) {
	cfg := pollerConfig(t)
	cfg.App.RequestTimeout.Duration = 500_000_000 // 500ms
	s := open(t, cfg, fastTiming())
	if _, err := s.Calibrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ endpoint, reason string }{
		{"fail", ReasonSoloFailed},
		{"slow", ReasonSoloTimeout},
		{"nothing", ReasonNoStatements},
		{"do", ""},
	} {
		t.Run(c.endpoint, func(t *testing.T) {
			s.Client.Timeout = cfg.App.RequestTimeout.Duration
			ep, _ := cfg.Endpoint(c.endpoint)
			_, reason, err := s.Solo(context.Background(), ep.Request())
			if err != nil || reason != c.reason {
				t.Fatalf("reason %q (%v), want %q", reason, err, c.reason)
			}
		})
	}
}

func TestAC2_5_WithPair(t *testing.T) {
	text := `version = 1
[database]
url = "postgres://u@127.0.0.1/x"
[app]
command = ["x"]
ready_url = "http://127.0.0.1:1/"
base_url = "http://127.0.0.1:1"
[[endpoint]]
name = "same"
path = "/a"
[[endpoint]]
name = "pair"
path = "/a"
body = "one"
[endpoint.with]
method = "DELETE"
path = "/b"
body = "two"
`
	cfg, err := config.Parse(text, t.TempDir(), "", func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	r1, r2 := cfg.Endpoints[0].Requests()
	if !reflect.DeepEqual(r1, r2) {
		t.Fatalf("without with: %+v and %+v differ", r1, r2)
	}
	p1, p2 := cfg.Endpoints[1].Requests()
	a1, a2 := AppRequest(p1), AppRequest(p2)
	if a1.Method != "POST" || a1.Path != "/a" || a1.Body != "one" || a2.Method != "DELETE" || a2.Path != "/b" || a2.Body != "two" {
		t.Fatalf("with pair: %+v, %+v", a1, a2)
	}
}
