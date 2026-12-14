package hints

import (
	"reflect"
	"strings"
	"testing"
)

const (
	sel   = "SELECT balance_cents FROM gift_cards WHERE code = $1"
	upd   = "UPDATE gift_cards SET balance_cents = $1 WHERE code = $2"
	ins   = "INSERT INTO orders (card_code, amount_cents) VALUES ($1, $2)"
	count = "SELECT count(*) FROM users WHERE email = $1"
	insU  = "INSERT INTO users (email) VALUES ($1)"
)

func tx(sqls ...string) []Statement {
	var out []Statement
	for _, s := range sqls {
		out = append(out, Statement{SQL: s, InTx: true})
	}
	return out
}

// TestAC7_1_HintsForTestbed checks the hints of §12.2 at each endpoint's
// first race.
func TestAC7_1_HintsForTestbed(t *testing.T) {
	naive := tx("begin", sel, upd, ins, "commit")
	autocommit := []Statement{{SQL: sel}, {SQL: upd}, {SQL: ins}}
	signup := tx("begin", count, insU, "commit")
	cases := []struct {
		name  string
		stmts []Statement
		k     int
		want  []string
	}{
		{"redeem-naive", naive, 2, []string{H1}},
		{"redeem-autocommit", autocommit, 1, []string{H3, H1}},
		{"signup-naive", signup, 2, []string{H2}},
		{"redeem-naive@3", naive, 3, []string{H4}},
		{"locked", tx("begin", sel+" FOR UPDATE", upd, "commit"), 2, []string{H4}},
		{"out of range", naive, 9, []string{H4}},
	}
	for _, c := range cases {
		if got := For(c.stmts, c.k); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	h1 := Text(H1, naive, 2)
	if !strings.Contains(h1, "UPDATE gift_cards SET balance_cents = balance_cents - $1 WHERE ... AND balance_cents >= $1") {
		t.Errorf("H1 text %q", h1)
	}
	for _, code := range []string{H1, H2, H3, H4} {
		if Text(code, nil, 0) == "" {
			t.Errorf("%s has no text", code)
		}
	}
	if strings.Contains(Plain(h1), "`") {
		t.Error("Plain kept a backtick")
	}
}
