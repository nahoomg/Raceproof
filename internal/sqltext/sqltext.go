// Package sqltext turns SQL text into fingerprints and extracts the little
// structure raceproof needs from it. It's pure: strings in, data out.
package sqltext

import (
	"strings"
)

// Normalize removes comments, replaces string, dollar-quoted and numeric
// literals with ?, keeps $1-style parameters, identifiers and keywords,
// collapses whitespace to single spaces and trims. Normalizing twice gives the
// same result.
func Normalize(sql string) string {
	var b strings.Builder
	b.Grow(len(sql))
	space := false // a separator is pending
	emit := func(s string) {
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteString(s)
	}
	n := len(sql)
	prevIdent := false // the last emitted token ends in an identifier character
	for i := 0; i < n; {
		c := sql[i]
		switch {
		case isSpace(c):
			space = true
			i++
			continue
		case c == '-' && i+1 < n && sql[i+1] == '-':
			for i < n && sql[i] != '\n' {
				i++
			}
			space = true
			continue
		case c == '/' && i+1 < n && sql[i+1] == '*':
			i = skipBlockComment(sql, i)
			space = true
			continue
		case c == '\'':
			i = skipString(sql, i+1, false)
			emit("?")
			prevIdent = false
			continue
		case (c == 'E' || c == 'e') && i+1 < n && sql[i+1] == '\'' && (!prevIdent || space):
			i = skipString(sql, i+2, true)
			emit("?")
			prevIdent = false
			continue
		case c == '"':
			j := skipQuotedIdent(sql, i+1)
			emit(sql[i:j])
			prevIdent = false
			i = j
			continue
		case c == '$':
			if prevIdent && !space {
				// part of an identifier such as foo$bar
				emit("$")
				i++
				continue
			}
			if i+1 < n && isDigit(sql[i+1]) {
				j := i + 1
				for j < n && isDigit(sql[j]) {
					j++
				}
				emit(sql[i:j])
				prevIdent = false
				i = j
				continue
			}
			if end, ok := dollarTag(sql, i); ok {
				tag := sql[i:end]
				k := strings.Index(sql[end:], tag)
				if k < 0 {
					i = n
				} else {
					i = end + k + len(tag)
				}
				emit("?")
				prevIdent = false
				continue
			}
			emit("$")
			prevIdent = false
			i++
			continue
		case isDigit(c) || (c == '.' && i+1 < n && isDigit(sql[i+1])):
			if prevIdent && !space && isDigit(c) {
				// digits inside an identifier, such as t1
				j := i
				for j < n && isIdentChar(sql[j]) {
					j++
				}
				emit(sql[i:j])
				prevIdent = true
				i = j
				continue
			}
			i = skipNumber(sql, i)
			emit("?")
			prevIdent = false
			continue
		case isIdentStart(c):
			j := i
			for j < n && isIdentChar(sql[j]) {
				j++
			}
			emit(sql[i:j])
			prevIdent = true
			i = j
			continue
		default:
			emit(sql[i : i+1])
			prevIdent = false
			i++
		}
	}
	return b.String()
}

// Fingerprint is the normalized text of sql.
func Fingerprint(sql string) string { return Normalize(sql) }

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}

func isIdentChar(c byte) bool { return isIdentStart(c) || isDigit(c) || c == '$' }

// skipBlockComment returns the index after the (possibly nested) comment that
// starts at i.
func skipBlockComment(s string, i int) int {
	depth := 0
	n := len(s)
	for i < n {
		switch {
		case s[i] == '/' && i+1 < n && s[i+1] == '*':
			depth++
			i += 2
		case s[i] == '*' && i+1 < n && s[i+1] == '/':
			depth--
			i += 2
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return n
}

// skipString returns the index after a string literal whose body starts at i.
// With backslash set, a backslash escapes the next byte (E'...').
func skipString(s string, i int, backslash bool) int {
	n := len(s)
	for i < n {
		switch s[i] {
		case '\\':
			if backslash {
				i += 2
				continue
			}
		case '\'':
			if i+1 < n && s[i+1] == '\'' {
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return n
}

func skipQuotedIdent(s string, i int) int {
	n := len(s)
	for i < n {
		if s[i] == '"' {
			if i+1 < n && s[i+1] == '"' {
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return n
}

// dollarTag reports whether a dollar-quote tag ($$ or $tag$) starts at i, and
// returns the index after it.
func dollarTag(s string, i int) (int, bool) {
	j := i + 1
	if j < len(s) && s[j] == '$' {
		return j + 1, true
	}
	if j >= len(s) || !(isIdentStart(s[j])) {
		return 0, false
	}
	for j < len(s) && (isIdentStart(s[j]) || isDigit(s[j])) {
		j++
	}
	if j < len(s) && s[j] == '$' {
		return j + 1, true
	}
	return 0, false
}

func skipNumber(s string, i int) int {
	n := len(s)
	for i < n && isDigit(s[i]) {
		i++
	}
	if i < n && s[i] == '.' {
		i++
		for i < n && isDigit(s[i]) {
			i++
		}
	}
	if i < n && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < n && (s[j] == '+' || s[j] == '-') {
			j++
		}
		if j < n && isDigit(s[j]) {
			for j < n && isDigit(s[j]) {
				j++
			}
			i = j
		}
	}
	return i
}

// Kind returns the statement's first keyword in upper case, such as SELECT or
// UPDATE, or "" when there is none. A WITH query's kind is the first of
// SELECT, INSERT, UPDATE or DELETE after its common table expressions.
func Kind(sql string) string {
	words := keywords(Normalize(sql))
	if len(words) == 0 {
		return ""
	}
	k := strings.ToUpper(words[0])
	if k == "WITH" {
		depth := 0
		for _, w := range tokens(Normalize(sql)) {
			switch w {
			case "(":
				depth++
			case ")":
				depth--
			default:
				if depth == 0 {
					switch u := strings.ToUpper(w); u {
					case "SELECT", "INSERT", "UPDATE", "DELETE":
						return u
					}
				}
			}
		}
	}
	return k
}

// keywords returns the identifier-like words of a normalized statement.
func keywords(norm string) []string {
	var out []string
	for _, t := range tokens(norm) {
		if t != "" && isIdentStart(t[0]) {
			out = append(out, t)
		}
	}
	return out
}

// tokens splits a normalized statement into words, quoted identifiers and
// single punctuation characters.
func tokens(norm string) []string {
	var out []string
	n := len(norm)
	for i := 0; i < n; {
		c := norm[i]
		switch {
		case isSpace(c):
			i++
		case c == '"':
			j := skipQuotedIdent(norm, i+1)
			out = append(out, norm[i:j])
			i = j
		case isIdentStart(c):
			j := i
			for j < n && isIdentChar(norm[j]) {
				j++
			}
			out = append(out, norm[i:j])
			i = j
		case c == '$' && i+1 < n && isDigit(norm[i+1]):
			j := i + 1
			for j < n && isDigit(norm[j]) {
				j++
			}
			out = append(out, norm[i:j])
			i = j
		default:
			out = append(out, norm[i:i+1])
			i++
		}
	}
	return out
}
