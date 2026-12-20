package utils

import "strings"

const (
	thinkOpen  = "<think>"
	thinkClose = "</think>"
)

// ThinkPiece is a part of a streamed answer: thinking or answer text. End marks
// the end of the thinking block.
type ThinkPiece struct {
	Think bool
	Text  string
	End   bool
}

// ThinkSplitter separates the <think>...</think> block of reasoning models from
// the answer while it streams. A tag may arrive whole, with text around it in
// one chunk, or cut across chunks. Only the first block is thinking; any later
// tag is answer text.
type ThinkSplitter struct {
	buf     string
	inThink bool
	done    bool
}

// Feed takes the next chunk and returns the text that is certain to be thinking
// or answer. The end of a chunk that could be the start of a tag is kept back.
func (s *ThinkSplitter) Feed(chunk string) []ThinkPiece {
	s.buf += chunk
	var out []ThinkPiece
	for s.buf != "" {
		switch {
		case s.done:
			out = append(out, ThinkPiece{Text: s.buf})
			s.buf = ""
		case !s.inThink:
			i := strings.Index(s.buf, thinkOpen)
			if i < 0 {
				keep := partialTag(s.buf, thinkOpen)
				out = appendText(out, false, s.buf[:len(s.buf)-keep])
				s.buf = s.buf[len(s.buf)-keep:]
				return out
			}
			out = appendText(out, false, s.buf[:i])
			s.buf = s.buf[i+len(thinkOpen):]
			s.inThink = true
		default:
			i := strings.Index(s.buf, thinkClose)
			if i < 0 {
				keep := partialTag(s.buf, thinkClose)
				out = appendText(out, true, s.buf[:len(s.buf)-keep])
				s.buf = s.buf[len(s.buf)-keep:]
				return out
			}
			out = appendText(out, true, s.buf[:i])
			out = append(out, ThinkPiece{Think: true, End: true})
			s.buf = strings.TrimLeft(s.buf[i+len(thinkClose):], "\n")
			s.inThink, s.done = false, true
		}
	}
	return out
}

// Flush returns what was kept back. A thinking block that was never closed
// ends here.
func (s *ThinkSplitter) Flush() []ThinkPiece {
	var out []ThinkPiece
	out = appendText(out, s.inThink, s.buf)
	if s.inThink {
		out = append(out, ThinkPiece{Think: true, End: true})
	}
	s.buf, s.inThink = "", false
	return out
}

func appendText(out []ThinkPiece, think bool, text string) []ThinkPiece {
	if text == "" {
		return out
	}
	return append(out, ThinkPiece{Think: think, Text: text})
}

// partialTag is the length of the longest end of s that starts tag.
func partialTag(s, tag string) int {
	for n := min(len(tag)-1, len(s)); n > 0; n-- {
		if strings.HasSuffix(s, tag[:n]) {
			return n
		}
	}
	return 0
}

// LiveWriter shows a streamed answer in a live panel: the thinking block in a
// Thinking panel, then the answer in a Response panel.
type LiveWriter struct {
	ch       chan<- ContentUpdateMsg
	split    ThinkSplitter
	thought  bool // a Thinking panel is open
	reasoned bool // something was shown as thinking
	answered bool // something was shown as the answer
}

// noAnswer explains an empty answer after the model reasoned: it ran out of
// tokens or context before writing one.
const noAnswer = "_The model stopped while thinking and wrote no answer: it likely reached its token or context limit._"

// NewLiveWriter writes to a panel started with StartSimplePanel.
func NewLiveWriter(ch chan<- ContentUpdateMsg) *LiveWriter {
	return &LiveWriter{ch: ch}
}

// Write shows the next chunk.
func (w *LiveWriter) Write(chunk string) {
	w.send(w.split.Feed(chunk))
}

// End shows what is left and closes the Response panel.
func (w *LiveWriter) End() {
	w.send(w.split.Flush())
	if w.thought {
		w.ch <- ContentUpdateMsg{PanelName: MessageThinking, Finalize: true}
		w.thought = false
	}
	if w.reasoned && !w.answered {
		w.ch <- ContentUpdateMsg{PanelName: MessageResponse, Content: noAnswer}
	}
	w.ch <- ContentUpdateMsg{PanelName: MessageResponse, Finalize: true}
}

func (w *LiveWriter) send(pieces []ThinkPiece) {
	for _, p := range pieces {
		switch {
		case p.End:
			// An empty thinking block shows no panel.
			if w.thought {
				w.ch <- ContentUpdateMsg{PanelName: MessageThinking, Finalize: true}
			}
			w.thought = false
		case p.Think:
			w.thought = true
			w.reasoned = w.reasoned || strings.TrimSpace(p.Text) != ""
			w.ch <- ContentUpdateMsg{PanelName: MessageThinking, Content: p.Text}
		default:
			w.answered = w.answered || strings.TrimSpace(p.Text) != ""
			w.ch <- ContentUpdateMsg{PanelName: MessageResponse, Content: p.Text}
		}
	}
}
