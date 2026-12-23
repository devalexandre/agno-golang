package eval

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBar(t *testing.T) {
	plain := textStyle{}
	for _, v := range []float64{0, 0.33, 0.5, 0.875, 1, 1.4, -1} {
		b := plain.bar(v)
		if n := utf8.RuneCountInString(b); n != barWidth {
			t.Errorf("bar(%v) has %d cells, want %d: %q", v, n, barWidth, b)
		}
	}
	if b := plain.bar(1); b != strings.Repeat("█", barWidth) {
		t.Errorf("bar(1) = %q", b)
	}
	if b := plain.bar(0); b != strings.Repeat("░", barWidth) {
		t.Errorf("bar(0) = %q", b)
	}
	if b := plain.bar(0.5); !strings.HasPrefix(b, strings.Repeat("█", barWidth/2)+"░") {
		t.Errorf("bar(0.5) = %q", b)
	}
}

func TestPrintColor(t *testing.T) {
	res := &SuiteResult{
		Profile:  "pr",
		ExitCode: ExitFailed,
		Gates: []GateResult{
			{Eval: "retrieval", Metric: "hit", Kind: "min", Value: 0.9, Limit: 0.8, Passed: true},
			{Eval: "retrieval", Metric: "mrr", Kind: "min", Value: 0.5, Limit: 0.6},
		},
		Retrieval: &RetrievalResult{K: 3, HitAtK: 1, MRR: 0.875},
	}

	var plain bytes.Buffer
	res.Print(&plain) // a buffer is not a terminal: no color
	out := plain.String()
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("plain report has ANSI codes:\n%s", out)
	}
	for _, want := range []string{"Profile pr: FAILED", "✓ ok   retrieval    hit", "✗ FAIL retrieval    mrr", "hit@3      1.000  " + strings.Repeat("█", barWidth)} {
		if !strings.Contains(out, want) {
			t.Errorf("plain report lacks %q:\n%s", want, out)
		}
	}

	var colored bytes.Buffer
	res.PrintColor(&colored, true)
	if !strings.Contains(colored.String(), "\x1b[31m✗ FAIL\x1b[0m") {
		t.Errorf("colored report lacks the red FAIL mark:\n%q", colored.String())
	}
}
