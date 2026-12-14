package dbstate

import (
	"sort"
	"strings"
)

// Column names a column of a table, such as public.orders.created_at.
type Column struct {
	Table string
	Name  string
	Index int
}

func (c Column) String() string { return c.Table + "." + c.Name }

// Canon is a canonical state: each table's rows with masked columns replaced
// by MaskValue, sorted (§6.5).
type Canon map[string][]string

// Canonical masks surrogate columns (unless exact_ids), ignore_columns and
// the given noise columns, and sorts each table's rows.
func (a *Admin) Canonical(raw State, noise []Column) Canon {
	extra := map[string]map[int]bool{}
	for _, c := range noise {
		if extra[c.Table] == nil {
			extra[c.Table] = map[int]bool{}
		}
		extra[c.Table][c.Index] = true
	}
	out := Canon{}
	for _, t := range a.tables {
		lines := raw[t.Name]
		rows := make([]string, len(lines))
		for i, line := range lines {
			fields := strings.Split(line, "\t")
			for j := range fields {
				if (j < len(t.mask) && t.mask[j]) || extra[t.Name][j] {
					fields[j] = MaskValue
				}
			}
			rows[i] = strings.Join(fields, "\t")
		}
		sort.Strings(rows)
		out[t.Name] = rows
	}
	return out
}

// NoiseColumns compares two raw states of the same one-at-a-time order: a
// column whose sorted list of values differs between them is noise (AC4.4).
// Columns that are masked anyway aren't listed.
func (a *Admin) NoiseColumns(x, y State) []Column {
	var out []Column
	for _, t := range a.tables {
		for j, name := range t.Columns {
			if t.mask[j] {
				continue
			}
			if !equalStrings(columnValues(x[t.Name], j), columnValues(y[t.Name], j)) {
				out = append(out, Column{Table: t.Name, Name: name, Index: j})
			}
		}
	}
	return out
}

func columnValues(lines []string, j int) []string {
	vals := make([]string, 0, len(lines))
	for _, line := range lines {
		fields := strings.Split(line, "\t")
		v := ""
		if j < len(fields) {
			v = fields[j]
		}
		vals = append(vals, v)
	}
	sort.Strings(vals)
	return vals
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Equal reports whether two canonical states are identical, string for
// string.
func (c Canon) Equal(o Canon) bool {
	if len(c) != len(o) {
		return false
	}
	for name, rows := range c {
		if !equalStrings(rows, o[name]) {
			return false
		}
	}
	return true
}

// TableDiff is how one table differs from a serial state.
type TableDiff struct {
	Table      string
	SerialRows int
	Rows       int
	Added      []string // rows in the state that the serial state lacks
	Removed    []string // rows in the serial state that the state lacks
}

// Diff compares c with each serial state and returns the per-table
// differences from the closest one: the one with the fewest differing rows.
// It returns nil when c equals one of them.
func Diff(c Canon, serial ...Canon) []TableDiff {
	var best []TableDiff
	bestCount := -1
	for _, s := range serial {
		d, n := diffOne(c, s)
		if n == 0 {
			return nil
		}
		if bestCount < 0 || n < bestCount {
			best, bestCount = d, n
		}
	}
	return best
}

func diffOne(c, s Canon) ([]TableDiff, int) {
	names := map[string]bool{}
	for n := range c {
		names[n] = true
	}
	for n := range s {
		names[n] = true
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	var out []TableDiff
	total := 0
	for _, n := range sorted {
		added, removed := multisetDiff(c[n], s[n])
		if len(added) == 0 && len(removed) == 0 {
			continue
		}
		total += len(added) + len(removed)
		out = append(out, TableDiff{Table: n, SerialRows: len(s[n]), Rows: len(c[n]), Added: added, Removed: removed})
	}
	return out, total
}

// multisetDiff returns the rows of a not in b and of b not in a, counting
// duplicates. Both are sorted.
func multisetDiff(a, b []string) (added, removed []string) {
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case j >= len(b) || (i < len(a) && a[i] < b[j]):
			added = append(added, a[i])
			i++
		case i >= len(a) || b[j] < a[i]:
			removed = append(removed, b[j])
			j++
		default:
			i++
			j++
		}
	}
	return added, removed
}
