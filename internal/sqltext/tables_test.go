package sqltext

import (
	"reflect"
	"testing"
)

func TestTables(t *testing.T) {
	cases := []struct {
		sql  string
		want []string
	}{
		{"SELECT balance_cents FROM gift_cards WHERE code = $1", []string{"gift_cards"}},
		{"select * from Public.Orders o join users u on u.id = o.user_id", []string{"public.orders", "users"}},
		{`SELECT 1 FROM "Weird ""Name""" AS w, b, c x WHERE 1 = 1`, []string{`Weird "Name"`, "b", "c"}},
		{"UPDATE gift_cards SET balance_cents = $1 WHERE code = $2", []string{"gift_cards"}},
		{"UPDATE ONLY a SET x = 1 FROM b WHERE a.id = b.id", []string{"a", "b"}},
		{"INSERT INTO orders (card_code, amount_cents) VALUES ($1, $2)", []string{"orders"}},
		{"INSERT INTO t VALUES (1) ON CONFLICT (id) DO UPDATE SET x = 1", []string{"t"}},
		{"DELETE FROM sessions WHERE id = 'from users'", []string{"sessions"}},
		{"SELECT * FROM a WHERE id IN (SELECT a_id FROM b) FOR UPDATE", []string{"a", "b"}},
		{"SELECT count(*) FROM users WHERE email = $1 -- from secret", []string{"users"}},
		{"SELECT * FROM (SELECT 1) s", nil},
		{"begin", nil},
	}
	for _, c := range cases {
		if got := Tables(c.sql); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Tables(%q) = %q, want %q", c.sql, got, c.want)
		}
	}
}

func TestHasLockingClause(t *testing.T) {
	cases := map[string]bool{
		"SELECT * FROM a WHERE id = 1 FOR UPDATE":                  true,
		"select * from a for no key update skip locked":            true,
		"SELECT * FROM a FOR SHARE":                                true,
		"SELECT * FROM a FOR KEY SHARE NOWAIT":                     true,
		"SELECT * FROM a WHERE note = 'for update'":                false,
		"SELECT * FROM a /* FOR UPDATE */":                         false,
		`SELECT "for" FROM a`:                                      false,
		"SELECT balance_cents FROM gift_cards WHERE x = $1":        false,
		"INSERT INTO t VALUES (1) ON CONFLICT DO UPDATE SET x = 1": false,
	}
	for sql, want := range cases {
		if got := HasLockingClause(sql); got != want {
			t.Errorf("HasLockingClause(%q) = %v, want %v", sql, got, want)
		}
	}
}

func TestSetColumn(t *testing.T) {
	if got := SetColumn("UPDATE gift_cards SET balance_cents = $1 WHERE code = $2"); got != "balance_cents" {
		t.Errorf("SetColumn = %q", got)
	}
	if got := SetColumn("SELECT 1"); got != "" {
		t.Errorf("SetColumn = %q", got)
	}
}
