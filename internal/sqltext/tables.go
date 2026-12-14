package sqltext

import "strings"

// Tables returns the tables a statement names after FROM, JOIN, UPDATE,
// INSERT INTO and DELETE FROM, in order and without repeats. Unquoted names
// are lower-cased, quoted ones keep their case without the quotes, and a
// schema stays as written: "public.orders" or "orders".
func Tables(sql string) []string {
	toks := tokens(Normalize(sql))
	var out []string
	seen := map[string]bool{}
	add := func(name string) {
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	upper := func(i int) string {
		if i >= 0 && i < len(toks) {
			return strings.ToUpper(toks[i])
		}
		return ""
	}
	for i := 0; i < len(toks); i++ {
		var start int
		list := false
		switch upper(i) {
		case "FROM":
			start, list = i+1, true
		case "JOIN":
			start = i + 1
		case "UPDATE":
			// Not the UPDATE of FOR UPDATE or ON CONFLICT DO UPDATE.
			if p := upper(i - 1); p == "FOR" || p == "DO" || p == "KEY" {
				continue
			}
			start = i + 1
		case "INTO":
			if upper(i-1) != "INSERT" {
				continue
			}
			start = i + 1
		default:
			continue
		}
		for {
			if upper(start) == "ONLY" || upper(start) == "LATERAL" {
				start++
			}
			name, next := qualifiedName(toks, start)
			add(name)
			if !list || name == "" {
				break
			}
			// Skip an alias, then continue a comma-separated FROM list.
			if upper(next) == "AS" {
				next++
			}
			if next < len(toks) && isIdentStart(toks[next][0]) && !reserved[upper(next)] {
				next++
			}
			if next < len(toks) && toks[next] == "," {
				start = next + 1
				continue
			}
			break
		}
	}
	return out
}

// reserved are words that end a FROM item, so they aren't aliases.
var reserved = map[string]bool{
	"WHERE": true, "JOIN": true, "INNER": true, "LEFT": true, "RIGHT": true, "FULL": true,
	"CROSS": true, "NATURAL": true, "ON": true, "USING": true, "GROUP": true, "ORDER": true,
	"LIMIT": true, "OFFSET": true, "FOR": true, "HAVING": true, "WINDOW": true, "UNION": true,
	"EXCEPT": true, "INTERSECT": true, "RETURNING": true, "SET": true, "FETCH": true,
}

// qualifiedName reads name(.name)* from toks[i], and returns it and the
// index after it. It returns "" when toks[i] isn't a name.
func qualifiedName(toks []string, i int) (string, int) {
	var parts []string
	for i < len(toks) {
		t := toks[i]
		if t == "" || (t[0] != '"' && !isIdentStart(t[0])) {
			break
		}
		if t[0] != '"' && reserved[strings.ToUpper(t)] && len(parts) == 0 {
			break
		}
		parts = append(parts, identName(t))
		i++
		if i < len(toks) && toks[i] == "." {
			i++
			continue
		}
		break
	}
	return strings.Join(parts, "."), i
}

func identName(t string) string {
	if strings.HasPrefix(t, `"`) {
		t = strings.TrimSuffix(strings.TrimPrefix(t, `"`), `"`)
		return strings.ReplaceAll(t, `""`, `"`)
	}
	return strings.ToLower(t)
}

// HasLockingClause reports whether a statement has FOR UPDATE, FOR NO KEY
// UPDATE, FOR SHARE or FOR KEY SHARE outside literals and comments.
func HasLockingClause(sql string) bool {
	toks := tokens(Normalize(sql))
	up := func(i int) string {
		if i < len(toks) {
			return strings.ToUpper(toks[i])
		}
		return ""
	}
	for i := range toks {
		if up(i) != "FOR" {
			continue
		}
		switch {
		case up(i+1) == "UPDATE", up(i+1) == "SHARE":
			return true
		case up(i+1) == "NO" && up(i+2) == "KEY" && up(i+3) == "UPDATE":
			return true
		case up(i+1) == "KEY" && up(i+2) == "SHARE":
			return true
		}
	}
	return false
}

// BaseName is a table name without its schema.
func BaseName(table string) string {
	if i := strings.LastIndex(table, "."); i >= 0 {
		return table[i+1:]
	}
	return table
}

// SetColumn returns the first column an UPDATE sets, or "".
func SetColumn(sql string) string {
	toks := tokens(Normalize(sql))
	for i, t := range toks {
		if strings.EqualFold(t, "SET") && i+1 < len(toks) {
			name, _ := qualifiedName(toks, i+1)
			return name
		}
	}
	return ""
}
