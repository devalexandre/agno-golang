package eval

import (
	"io"
	"math"
	"os"
	"strings"

	"golang.org/x/term"
)

// UseColor reports whether reports written to w should carry ANSI colors: w
// is a terminal, NO_COLOR is unset and TERM is not "dumb". Files, pipes and
// CI logs get plain text.
func UseColor(w io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// textStyle colors report text when color is on and leaves it plain otherwise.
type textStyle struct{ color bool }

func (s textStyle) wrap(code, text string) string {
	if !s.color || text == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func (s textStyle) bold(t string) string   { return s.wrap("1", t) }
func (s textStyle) dim(t string) string    { return s.wrap("2", t) }
func (s textStyle) red(t string) string    { return s.wrap("31", t) }
func (s textStyle) green(t string) string  { return s.wrap("32", t) }
func (s textStyle) yellow(t string) string { return s.wrap("33", t) }
func (s textStyle) cyan(t string) string   { return s.wrap("36", t) }

// barWidth is the number of cells of a full metric bar.
const barWidth = 24

// eighths are the partial blocks, from one eighth of a cell to seven.
var eighths = []string{"▏", "▎", "▍", "▌", "▋", "▊", "▉"}

// bar draws v, a score in [0,1], as a bar of barWidth cells: full blocks, one
// partial block and a light track for the rest. With color, the filled part
// is cyan from 0.8, yellow from 0.5 and red below.
func (s textStyle) bar(v float64) string {
	if math.IsNaN(v) {
		v = 0
	}
	v = math.Max(0, math.Min(1, v))
	units := int(math.Round(v * barWidth * 8))
	full, part := units/8, units%8
	fill := strings.Repeat("█", full)
	cells := full
	if part > 0 {
		fill += eighths[part-1]
		cells++
	}
	track := strings.Repeat("░", barWidth-cells)
	switch {
	case v >= 0.8:
		fill = s.cyan(fill)
	case v >= 0.5:
		fill = s.yellow(fill)
	default:
		fill = s.red(fill)
	}
	return fill + s.dim(track)
}

// mark is the ✓/✗ prefix of a gate line, keeping the ok/FAIL words so logs
// stay greppable.
func (s textStyle) mark(passed bool) string {
	if passed {
		return s.green("✓ ok  ")
	}
	return s.red("✗ FAIL")
}

// verdict colors a suite verdict: green passed, yellow review, red failed.
func (s textStyle) verdict(code int, text string) string {
	switch code {
	case ExitPassed:
		return s.bold(s.green(text))
	case ExitNeedsReview:
		return s.bold(s.yellow(text))
	default:
		return s.bold(s.red(text))
	}
}
