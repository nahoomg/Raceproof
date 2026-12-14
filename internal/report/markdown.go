package report

import (
	"fmt"
	"strings"

	"github.com/nahoomg/raceproof/internal/explore"
)

// Marker is the Markdown report's first line; the Action finds its sticky
// comment by it.
const Marker = "<!-- raceproof-report -->"

// MaxMarkdown is GitHub's comment size limit, in characters.
const MaxMarkdown = 65536

const timelineOmitted = "_Timeline omitted to keep this comment under GitHub's size limit._"

// Markdown renders the PR comment of §4.5. It stays under MaxMarkdown by
// dropping Mermaid timelines, the last first, then by cutting the end.
func Markdown(r *Report, opts Options) string {
	var head strings.Builder
	head.WriteString(Marker + "\n")
	fmt.Fprintf(&head, "## raceproof: %s with a race, out of %d\n\n", plural(r.Counts.Race, "endpoint", "endpoints"), len(r.Endpoints))
	head.WriteString("| Endpoint | Verdict | Interleavings |\n|---|---|---|\n")
	for _, e := range r.ordered() {
		fmt.Fprintf(&head, "| `%s` | %s %s | %d |\n", e.Name, emoji(e.Verdict), cell(verdictPhrase(e)), len(e.Interleavings))
	}
	var sections, diagrams []string
	for _, e := range r.ordered() {
		il := e.firstRace()
		if il == nil {
			continue
		}
		before, diagram, after := raceSection(e, il)
		sections = append(sections, before, after)
		diagrams = append(diagrams, diagram)
	}
	foot := fmt.Sprintf("<sub>raceproof %s · \"No race found\" means none of the interleavings raceproof tried changed the outcome. It isn't a guarantee.</sub>\n", opts.Version)

	render := func(keep int) string {
		var b strings.Builder
		b.WriteString(head.String())
		for i := range diagrams {
			b.WriteString("\n")
			b.WriteString(sections[2*i])
			if i < keep {
				b.WriteString(diagrams[i])
			} else {
				b.WriteString(timelineOmitted + "\n\n")
			}
			b.WriteString(sections[2*i+1])
		}
		b.WriteString("\n" + foot)
		return scrub(b.String(), opts.Secrets)
	}
	for keep := len(diagrams); keep >= 0; keep-- {
		if s := render(keep); len([]rune(s)) <= MaxMarkdown {
			return s
		}
	}
	s := []rune(render(0))
	const cut = "\n\n_Report cut to fit GitHub's size limit; see the JSON report._\n"
	return string(s[:MaxMarkdown-len([]rune(cut))]) + cut
}

func emoji(verdict string) string {
	switch verdict {
	case explore.VerdictRace:
		return "❌"
	case explore.VerdictNoRaceFound:
		return "✅"
	case explore.VerdictInconclusive:
		return "⚠️"
	}
	return "⏭️"
}

// cell escapes a table cell.
func cell(s string) string { return strings.ReplaceAll(s, "|", `\|`) }

// code wraps s in a code span that survives backticks inside it.
func code(s string) string {
	if strings.Contains(s, "`") {
		return "`` " + s + " ``"
	}
	return "`" + s + "`"
}

// raceSection returns the endpoint's race section in three parts: the text
// before the diagram, the diagram, and the text after it.
func raceSection(e *Endpoint, il *Interleaving) (before, diagram, after string) {
	var b strings.Builder
	fmt.Fprintf(&b, "### ❌ `%s`: race at hold point %s\n", e.Name, holdName(il))
	fmt.Fprintf(&b, "%s One at a time, the statuses are %s. Interleaved, they're %s, in %d runs out of %d.",
		heldAfter(il, code), statusPair(serialStatuses(e)), statusPair(il.Statuses), il.DifferingRuns, il.Runs)
	if il.WaitedForLock {
		fmt.Fprintf(&b, " Request %d waited for a lock that request %d held, and the outcome still changed.", 3-il.Held, il.Held)
	}
	b.WriteString("\n\n")
	if len(il.Diff) > 0 {
		b.WriteString("| Table | One at a time | Interleaved |\n|---|---|---|\n")
		for _, d := range il.Diff {
			in := rows(d.Rows)
			if d.Changed > 0 {
				in += fmt.Sprintf(" (%d changed)", d.Changed)
			}
			fmt.Fprintf(&b, "| `%s` | %s | %s |\n", d.Table, rows(d.SerialRows), in)
		}
		b.WriteString("\n")
	}
	before = b.String()
	diagram = Mermaid(il)

	var a strings.Builder
	for i, h := range il.Hints {
		if i < len(il.HintText) {
			fmt.Fprintf(&a, "**Likely fix (%s):** %s\n\n", h, lowerFirst(il.HintText[i]))
		}
	}
	if others := otherRaces(e, il); len(others) > 0 {
		fmt.Fprintf(&a, "Also a race at hold points %s.\n\n", strings.Join(others, ", "))
	}
	fmt.Fprintf(&a, "Replay it locally: `raceproof replay %s`\n", il.ID)
	return before, diagram, a.String()
}

func otherRaces(e *Endpoint, first *Interleaving) []string {
	var out []string
	for i := range e.Interleavings {
		il := &e.Interleavings[i]
		if il.Result == explore.ResultRace && il.ID != first.ID {
			out = append(out, holdName(il))
		}
	}
	return out
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// Mermaid renders an interleaving's timeline as a sequence diagram.
func Mermaid(il *Interleaving) string {
	var b strings.Builder
	b.WriteString("```mermaid\nsequenceDiagram\n  participant R1 as Request 1\n  participant DB as Postgres\n  participant R2 as Request 2\n")
	for _, ev := range il.Timeline {
		r := fmt.Sprintf("R%d", ev.Request)
		switch ev.Marker {
		case "":
			fmt.Fprintf(&b, "  %s->>DB: %s\n", r, mermaidText(ev.SQL))
		case explore.MarkHold:
			fmt.Fprintf(&b, "  Note over %s: held by raceproof\n", r)
		case explore.MarkLockWait:
			fmt.Fprintf(&b, "  Note over %s: waits for a lock\n", r)
		case explore.MarkRelease:
			fmt.Fprintf(&b, "  Note over %s: released\n", r)
		case explore.MarkResponse:
			fmt.Fprintf(&b, "  Note over %s: %d\n", r, ev.Status)
		}
	}
	b.WriteString("```\n\n")
	return b.String()
}

// mermaidText escapes the characters that end or break a Mermaid message,
// and shortens long statements.
func mermaidText(s string) string {
	if r := []rune(s); len(r) > 160 {
		s = string(r[:157]) + "..."
	}
	var b strings.Builder
	for _, c := range s {
		switch c {
		case '#':
			b.WriteString("#35;")
		case ';':
			b.WriteString("#59;")
		case '\n', '\r':
			b.WriteByte(' ')
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}
