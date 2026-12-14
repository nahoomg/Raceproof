package sqltext

import "testing"

func TestNormalize(t *testing.T) {
	cases := []struct{ in, want string }{
		{"SELECT balance_cents FROM gift_cards WHERE code = $1", "SELECT balance_cents FROM gift_cards WHERE code = $1"},
		{"SELECT balance_cents FROM gift_cards WHERE code = 'GIFT50'", "SELECT balance_cents FROM gift_cards WHERE code = ?"},
		{"UPDATE gift_cards SET balance_cents = '0' WHERE code = 'GIFT50'", "UPDATE gift_cards SET balance_cents = ? WHERE code = ?"},
		{"  select  1,\n\t2.5e-3 ,  .5 -- trailing\n", "select ?, ? , ?"},
		{"select /* a /* nested */ comment */ x", "select x"},
		{"select 'it''s', E'a\\'b', $$x'y$$, $tag$ $$ $tag$", "select ?, ?, ?, ?"},
		{`select "Weird  Name", t1.c2 from t1`, `select "Weird  Name", t1.c2 from t1`},
		{"select foo$bar, $1, $12", "select foo$bar, $1, $12"},
		{"select -/**/-1", "select - -?"},
		{"begin", "begin"},
		{"a.5", "a?"},
		{"x.5.5", "x??"},
		{"", ""},
	}
	for _, c := range cases {
		if got := Normalize(c.in); got != c.want {
			t.Errorf("Normalize(%q) = %q, want %q", c.in, got, c.want)
		}
		if again := Normalize(Normalize(c.in)); again != Normalize(c.in) {
			t.Errorf("not idempotent on %q: %q", c.in, again)
		}
	}
}

func TestKind(t *testing.T) {
	cases := map[string]string{
		"select 1":       "SELECT",
		"  update t set": "UPDATE",
		"/* x */ insert": "INSERT",
		"WITH a AS (SELECT 1) UPDATE t SET x = 1": "UPDATE",
		"begin": "BEGIN",
		"":      "",
	}
	for in, want := range cases {
		if got := Kind(in); got != want {
			t.Errorf("Kind(%q) = %q, want %q", in, got, want)
		}
	}
}

func FuzzNormalize(f *testing.F) {
	for _, s := range []string{
		"SELECT balance_cents FROM gift_cards WHERE code = 'GIFT50'",
		"select $$a$$, $x$b$x$, E'\\'', \"q\"\"q\", 1.5e10, -- c\n/* /* */ */",
		"$1$a$", "x$1", "e'", "1e", ".5.5", "'", "\"", "/*", "$a",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		once := Normalize(s)
		if twice := Normalize(once); twice != once {
			t.Fatalf("not idempotent:\n in    %q\n once  %q\n twice %q", s, once, twice)
		}
	})
}
