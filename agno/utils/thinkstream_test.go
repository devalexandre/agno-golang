package utils

import (
	"fmt"
	"strings"
	"testing"
)

// split feeds the chunks and returns the thinking and the answer.
func split(chunks ...string) (think, answer string, ends int) {
	var s ThinkSplitter
	var pieces []ThinkPiece
	for _, c := range chunks {
		pieces = append(pieces, s.Feed(c)...)
	}
	pieces = append(pieces, s.Flush()...)
	var t, a strings.Builder
	for _, p := range pieces {
		switch {
		case p.End:
			ends++
		case p.Think:
			t.WriteString(p.Text)
		default:
			a.WriteString(p.Text)
		}
	}
	return t.String(), a.String(), ends
}

func TestThinkSplitter(t *testing.T) {
	for name, c := range map[string]struct {
		chunks        []string
		think, answer string
		ends          int
	}{
		"one chunk":         {[]string{"<think>hmm</think>Answer."}, "hmm", "Answer.", 1},
		"text around":       {[]string{"Hi. <think>hmm</think>\n\nAnswer."}, "hmm", "Hi. Answer.", 1},
		"tags cut":          {[]string{"<th", "ink>h", "m</thi", "nk>Ans", "wer."}, "hm", "Answer.", 1},
		"no think":          {[]string{"plain ", "<b>text</b> a < b"}, "", "plain <b>text</b> a < b", 0},
		"never closed":      {[]string{"<think>still thinking"}, "still thinking", "", 1},
		"second is answer":  {[]string{"<think>a</think>x<think>y</think>"}, "a", "x<think>y</think>", 1},
		"ends with partial": {[]string{"answer <thi"}, "", "answer <thi", 0},
		"accents":           {[]string{"<think>ação</think>construção"}, "ação", "construção", 1},
	} {
		think, answer, ends := split(c.chunks...)
		if think != c.think || answer != c.answer || ends != c.ends {
			t.Errorf("%s: think %q answer %q ends %d", name, think, answer, ends)
		}
	}
}

func TestLiveWriterSkipsEmptyThinking(t *testing.T) {
	ch := make(chan ContentUpdateMsg, 16)
	w := NewLiveWriter(ch)
	w.Write("<think></think>Answer")
	w.End()
	close(ch)
	var got []string
	for u := range ch {
		got = append(got, fmt.Sprintf("%s:%q:%v", u.PanelName, u.Content, u.Finalize))
	}
	if strings.Join(got, " ") != `Response:"Answer":false Response:"":true` {
		t.Fatalf("%v", got)
	}
}

func TestLiveWriterExplainsAMissingAnswer(t *testing.T) {
	ch := make(chan ContentUpdateMsg, 16)
	w := NewLiveWriter(ch)
	w.Write("<think>Let me plan the trip and")
	w.End()
	close(ch)
	var got []string
	for u := range ch {
		got = append(got, fmt.Sprintf("%s:%q:%v", u.PanelName, u.Content, u.Finalize))
	}
	want := `Thinking:"Let me plan the trip and":false Thinking:"":true Response:` + fmt.Sprintf("%q", noAnswer) + `:false Response:"":true`
	if strings.Join(got, " ") != want {
		t.Fatalf("%v", got)
	}
}

func TestFitScreenKeepsTheViewOnScreen(t *testing.T) {
	// Without a terminal the size is 80x24.
	var lines []string
	for i := range 100 {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	view, rows := fitScreen(strings.Join(lines, "\n"))
	if rows > 23 || strings.Count(view, "\n") != rows || !strings.Contains(view, "line 99") || strings.Contains(view, "line 0\n") {
		t.Fatalf("%d rows:\n%s", rows, view)
	}
	if !strings.Contains(view, "lines above") {
		t.Fatal("the hidden top is not announced")
	}
	// A line twice as wide as the screen takes two rows.
	if _, rows := fitScreen(strings.Repeat("x", 150)); rows != 2 {
		t.Fatalf("wide line: %d rows", rows)
	}
	if view, rows := fitScreen("a\nb"); rows != 2 || view != "a\nb\n" {
		t.Fatalf("short panel changed: %q %d", view, rows)
	}
}
