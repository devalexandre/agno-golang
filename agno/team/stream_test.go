package team

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/guardrails"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/muesli/termenv"
)

// streamingModel streams its chunks. With hold set, it waits for it after the
// first chunk, so a test can see that the chunk arrived before the run ended.
type streamingModel struct {
	memberModel
	chunks []string
	hold   chan struct{}
}

func (m *streamingModel) InvokeStream(ctx context.Context, _ []models.Message, opts ...models.Option) error {
	co := &models.CallOptions{}
	for _, o := range opts {
		o(co)
	}
	for i, c := range m.chunks {
		if err := co.StreamingFunc(ctx, []byte(c)); err != nil {
			return err
		}
		if i == 0 && m.hold != nil {
			<-m.hold
		}
	}
	return nil
}

var answerChunks = []string{"A constru", "ção ", "está pronta."}

func streamingTeam(t *testing.T, mode TeamMode, leader models.AgnoModelInterface, member models.AgnoModelInterface, cfg TeamConfig) *Team {
	t.Helper()
	cfg.Context, cfg.Name, cfg.Mode, cfg.Model = context.Background(), "t", mode, leader
	cfg.Members = []*agent.Agent{namedAgent(t, agent.AgentConfig{Context: context.Background(), Name: "writer", Model: member})}
	return NewTeam(cfg)
}

func collect(t *testing.T, tm *Team, opts ...RunOption) ([]string, error) {
	t.Helper()
	var got []string
	err := tm.RunStreamWithOptions("go", func(c []byte) error {
		if !utf8.Valid(c) {
			t.Errorf("chunk cuts a character: %q", c)
		}
		got = append(got, string(c))
		return nil
	}, opts...)
	return got, err
}

func TestRunStreamSendsTheAnswerWhileItIsWritten(t *testing.T) {
	for _, mode := range []TeamMode{CoordinateMode, CollaborateMode} {
		t.Run(string(mode), func(t *testing.T) {
			leader := &streamingModel{memberModel: memberModel{answer: "NO CONFLICTS"}, chunks: answerChunks, hold: make(chan struct{})}
			tm := streamingTeam(t, mode, leader, &memberModel{answer: "draft"}, TeamConfig{})
			first, done := make(chan string, 1), make(chan error, 1)
			var got []string
			go func() {
				done <- tm.RunStreamWithOptions("go", func(c []byte) error {
					if len(got) == 0 {
						first <- string(c)
					}
					got = append(got, string(c))
					return nil
				})
			}()
			select {
			case c := <-first:
				if c != answerChunks[0] {
					t.Fatalf("first chunk %q", c)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("nothing was streamed while the model was writing")
			}
			select {
			case <-done:
				t.Fatal("the run ended before the model finished")
			default:
			}
			close(leader.hold)
			if err := <-done; err != nil || strings.Join(got, "|") != strings.Join(answerChunks, "|") {
				t.Fatalf("%v %q", err, got)
			}
		})
	}
}

func TestRunStreamInRouteModeStreamsTheMember(t *testing.T) {
	member := &streamingModel{chunks: answerChunks}
	tm := streamingTeam(t, RouteMode, &memberModel{answer: "plan"}, member, TeamConfig{})
	got, err := collect(t, tm)
	if err != nil || strings.Join(got, "|") != strings.Join(answerChunks, "|") {
		t.Fatalf("%v %q", err, got)
	}
}

func TestRunStreamWithoutStreamingModel(t *testing.T) {
	tm := streamingTeam(t, CoordinateMode, &memberModel{answer: "final"}, &memberModel{answer: "draft"}, TeamConfig{})
	got, err := collect(t, tm)
	if err != nil || len(got) != 1 || !strings.HasPrefix(got[0], "final") {
		t.Fatalf("%v %q", err, got)
	}
}

func TestRunStreamHoldsTheAnswerForOutputGuardrails(t *testing.T) {
	leader := &streamingModel{chunks: []string{"call me at ", "555-123-4567"}}
	redact := guardrails.NewPIIDetectionGuardrail(guardrails.WithPIIMode(guardrails.PIIModeRedact))
	tm := streamingTeam(t, CoordinateMode, leader, &memberModel{answer: "draft"}, TeamConfig{OutputGuardrails: []guardrails.Guardrail{redact}})
	got, err := collect(t, tm)
	if err != nil || len(got) != 1 || strings.Contains(got[0], "555-123-4567") {
		t.Fatalf("the unchecked answer was streamed: %v %q", err, got)
	}
}

// captureStdout returns what fn printed.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	out := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		out <- string(b)
	}()
	defer func() { os.Stdout = old }()
	fn()
	w.Close()
	return <-out
}

func TestPrintResponseShowsTheTeamInColor(t *testing.T) {
	// A pipe has no colors; force them, as a terminal would show them.
	profile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(profile) })

	for _, stream := range []bool{true, false} {
		leader := &streamingModel{memberModel: memberModel{answer: "NO CONFLICTS"}, chunks: []string{"<think>weighing", " the drafts</think>", "The final ", "answer."}}
		tm := streamingTeam(t, CoordinateMode, leader, &memberModel{answer: "draft from writer"}, TeamConfig{ShowMembersResponses: true})
		if !stream {
			leader.memberModel.answer = "<think>weighing the drafts</think>The final answer."
			leader.chunks = nil
		}
		out := captureStdout(t, func() { tm.PrintResponse("Write it", stream, false) })
		plain := out
		for _, want := range []string{"Message", "Write it", "writer", "draft from writer", "Thinking", "weighing the drafts", "Response", "The final answer."} {
			if !strings.Contains(stripANSI(plain), want) {
				t.Errorf("stream=%v: %q missing in:\n%s", stream, want, stripANSI(plain))
			}
		}
		if !strings.Contains(out, "\x1b[") {
			t.Errorf("stream=%v: no colors", stream)
		}
		// Each panel once, in order: member, thinking, answer.
		s := stripANSI(plain)
		if strings.Count(s, "The final answer.") != 1 || strings.Index(s, "draft from writer") > strings.Index(s, "weighing") ||
			strings.Index(s, "weighing") > strings.Index(s, "The final answer.") || strings.Contains(s, "<think>") {
			t.Errorf("stream=%v: panels out of order or repeated:\n%s", stream, s)
		}
	}
}

func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			i += 2
			for i < len(s) && (s[i] < 0x40 || s[i] > 0x7e) {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
