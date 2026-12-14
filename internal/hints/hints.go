// Package hints suggests a likely fix for a race from the held request's
// trace (SPEC §6.8). It is pure: statements in, hint codes and text out.
package hints

import (
	"strings"

	"github.com/nahoomg/raceproof/internal/sqltext"
)

// Hint codes.
const (
	H1 = "H1" // read, then update
	H2 = "H2" // check, then insert
	H3 = "H3" // no transaction
	H4 = "H4" // otherwise
)

// Statement is one statement of the held request's trace.
type Statement struct {
	SQL  string
	InTx bool
}

// For returns the hints for a race whose held request ran stmts and was
// held after statement k (counted from 1), in the order they should be
// shown. H3 comes first when it applies; H4 only when nothing else does.
func For(stmts []Statement, k int) []string {
	if k < 1 || k > len(stmts) {
		return []string{H4}
	}
	hold := stmts[k-1]
	after := stmts[k:]
	var out []string
	if !hold.InTx {
		for _, s := range after {
			if isWrite(s.SQL) {
				if !s.InTx {
					out = append(out, H3)
				}
				break
			}
		}
	}
	if sqltext.Kind(hold.SQL) == "SELECT" && !sqltext.HasLockingClause(hold.SQL) {
		read := map[string]bool{}
		for _, t := range sqltext.Tables(hold.SQL) {
			read[sqltext.BaseName(t)] = true
		}
		var h1, h2 bool
		for _, s := range after {
			kind := sqltext.Kind(s.SQL)
			if kind != "UPDATE" && kind != "INSERT" {
				continue
			}
			tables := sqltext.Tables(s.SQL)
			if len(tables) == 0 || !read[sqltext.BaseName(tables[0])] {
				continue
			}
			if kind == "UPDATE" {
				h1 = true
			} else {
				h2 = true
			}
		}
		if h1 {
			out = append(out, H1)
		}
		if h2 {
			out = append(out, H2)
		}
	}
	if len(out) == 0 {
		out = append(out, H4)
	}
	return out
}

func isWrite(sql string) bool {
	switch sqltext.Kind(sql) {
	case "INSERT", "UPDATE", "DELETE", "MERGE":
		return true
	}
	return false
}

// Text returns a hint's text. For H1 it names the table and column of the
// held request's first UPDATE on a table the hold statement read, when one
// is found.
func Text(code string, stmts []Statement, k int) string {
	switch code {
	case H1:
		table, column := "<table>", "<column>"
		if k >= 1 && k <= len(stmts) {
			read := map[string]bool{}
			for _, t := range sqltext.Tables(stmts[k-1].SQL) {
				read[sqltext.BaseName(t)] = true
			}
			for _, s := range stmts[k:] {
				if sqltext.Kind(s.SQL) != "UPDATE" {
					continue
				}
				ts := sqltext.Tables(s.SQL)
				if len(ts) > 0 && read[sqltext.BaseName(ts[0])] {
					table = ts[0]
					if c := sqltext.SetColumn(s.SQL); c != "" {
						column = c
					}
					break
				}
			}
		}
		return "Lock the row you read, with `SELECT ... FOR UPDATE` in the same transaction, or make the change one atomic statement: " +
			"`UPDATE " + table + " SET " + column + " = " + column + " - $1 WHERE ... AND " + column + " >= $1`."
	case H2:
		return "Let the database enforce it: add a UNIQUE (or exclusion) constraint on the columns you check, and handle the conflict with " +
			"`INSERT ... ON CONFLICT DO NOTHING`, or turn error 23505 into a 409."
	case H3:
		return "These statements run outside a transaction, so each one commits on its own. Put them in one transaction first."
	case H4:
		return "Serialize this critical section: lock the rows it depends on with `SELECT ... FOR UPDATE`, " +
			"or run it at SERIALIZABLE isolation and retry on SQLSTATE 40001."
	}
	return ""
}

// Plain strips the Markdown backticks from a hint's text, for the terminal.
func Plain(text string) string { return strings.ReplaceAll(text, "`", "") }
