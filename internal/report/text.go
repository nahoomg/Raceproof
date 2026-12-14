package report

import (
	"fmt"
	"io"
	"strings"

	"github.com/nahoomg/raceproof/internal/explore"
	"github.com/nahoomg/raceproof/internal/hints"
)

const (
	ansiReset  = "\x1b[0m"
	ansiRed    = "\x1b[31m"
	ansiGreen  = "\x1b[32m"
	ansiYellow = "\x1b[33m"
	ansiDim    = "\x1b[2m"
	ansiBold   = "\x1b[1m"
)

type painter bool

func (p painter) paint(color, s string) string {
	if !p {
		return s
	}
	return color + s + ansiReset
}

// Text writes the text report (AC6.1): every endpoint, races first, then a
// summary line.
func Text(w io.Writer, r *Report, opts Options) error {
	var b strings.Builder
	p := painter(opts.Color)
	for _, e := range r.ordered() {
		switch e.Verdict {
		case explore.VerdictRace:
			fmt.Fprintf(&b, "%s %s: %s\n", p.paint(ansiRed, "✗"), p.paint(ansiBold, e.Name), p.paint(ansiRed, verdictPhrase(e)))
			writeRace(&b, e, e.firstRace(), "  ")
		case explore.VerdictNoRaceFound:
			fmt.Fprintf(&b, "%s %s: %s\n", p.paint(ansiGreen, "✓"), e.Name, verdictPhrase(e))
		case explore.VerdictInconclusive:
			fmt.Fprintf(&b, "%s %s: %s\n", p.paint(ansiYellow, "?"), e.Name, p.paint(ansiYellow, verdictPhrase(e)))
		default:
			fmt.Fprintf(&b, "%s %s: %s\n", p.paint(ansiDim, "-"), e.Name, p.paint(ansiDim, verdictPhrase(e)))
		}
	}
	fmt.Fprintf(&b, "\n%s\n", summaryLine(r))
	_, err := io.WriteString(w, scrub(b.String(), opts.Secrets))
	return err
}

func writeRace(b *strings.Builder, e *Endpoint, il *Interleaving, indent string) {
	if il == nil {
		return
	}
	for _, rq := range e.Requests {
		fmt.Fprintf(b, "%s%s %s\n", indent, rq.Method, rq.Path)
	}
	fmt.Fprintf(b, "%s%s\n", indent, heldAfter(il, func(s string) string { return s }))
	fmt.Fprintf(b, "%sOne at a time, the statuses are %s. Interleaved, they're %s, in %d runs out of %d.\n",
		indent, statusPair(serialStatuses(e)), statusPair(il.Statuses), il.DifferingRuns, il.Runs)
	if il.WaitedForLock {
		fmt.Fprintf(b, "%sRequest %d waited for a lock that request %d held, and the outcome still changed.\n", indent, 3-il.Held, il.Held)
	}
	for _, d := range il.Diff {
		fmt.Fprintf(b, "%s%s: %s\n", indent, d.Table, diffLine(d))
	}
	for i, h := range il.Hints {
		if i < len(il.HintText) {
			fmt.Fprintf(b, "%sLikely fix (%s): %s\n", indent, h, hints.Plain(il.HintText[i]))
		}
	}
	fmt.Fprintf(b, "%sReplay: raceproof replay %s\n\n", indent, il.ID)
}

// summaryLine is the report's last line.
func summaryLine(r *Report) string {
	c := r.Counts
	return fmt.Sprintf("%s with a race, %d with no race found, %d inconclusive, %d skipped, in %.1fs",
		plural(c.Race, "endpoint", "endpoints"), c.NoRaceFound, c.Inconclusive, c.Skipped, r.Seconds)
}

// Timeline writes one interleaving's timeline for replay (§6.9): one line
// per event, then the statuses and the state diff.
func Timeline(w io.Writer, e *Endpoint, il *Interleaving, opts Options) error {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s\n", il.ID, heldAfter(il, func(s string) string { return s }))
	for _, ev := range il.Timeline {
		line := ""
		switch ev.Marker {
		case "":
			line = fmt.Sprintf("%-3d %s  %s", ev.N, ev.SQL, ev.Tag)
		case explore.MarkHold:
			line = "-- held by raceproof --"
		case explore.MarkLockWait:
			line = "-- waits for a lock --"
		case explore.MarkRelease:
			line = "-- released --"
		case explore.MarkResponse:
			line = fmt.Sprintf("-- responds %d --", ev.Status)
		}
		fmt.Fprintf(&b, "%8.1f ms  R%d  %s\n", ev.Ms, ev.Request, strings.TrimRight(line, " "))
	}
	fmt.Fprintf(&b, "\nOne at a time: %s. Interleaved: %s.\n", statusPair(serialStatuses(e)), statusPair(il.Statuses))
	switch {
	case il.Result == explore.ResultInconclusive:
		fmt.Fprintf(&b, "Inconclusive: %s.\n", deref(il.Reason))
	case len(il.Diff) == 0:
		b.WriteString("The final state matches a one-at-a-time state: the race didn't reproduce in this run.\n")
	default:
		b.WriteString("The final state matches no one-at-a-time state:\n")
		for _, d := range il.Diff {
			fmt.Fprintf(&b, "  %s: %s\n", d.Table, diffLine(d))
			for _, row := range d.Removed {
				fmt.Fprintf(&b, "    - %s\n", row)
			}
			for _, row := range d.Added {
				fmt.Fprintf(&b, "    + %s\n", row)
			}
		}
	}
	_, err := io.WriteString(w, scrub(b.String(), opts.Secrets))
	return err
}
