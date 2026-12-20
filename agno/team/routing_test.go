package team

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/tools"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

// leaderModel gives its answers in order.
type leaderModel struct {
	memberModel
	answers []string
	asked   [][]models.Message
}

func (m *leaderModel) Invoke(_ context.Context, msgs []models.Message, _ ...models.Option) (*models.MessageResponse, error) {
	m.asked = append(m.asked, msgs)
	if len(m.answers) < len(m.asked) {
		return nil, errors.New("asked too often")
	}
	return &models.MessageResponse{Role: "assistant", Model: "leader", Content: m.answers[len(m.asked)-1]}, nil
}

func namedAgent(t *testing.T, cfg agent.AgentConfig) *agent.Agent {
	t.Helper()
	if cfg.Model == nil {
		cfg.Model = &memberModel{answer: "from " + cfg.Name}
	}
	a, err := agent.NewAgent(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestSelectedMember(t *testing.T) {
	var members []*agent.Agent
	for _, name := range []string{"Support", "Support Billing", "news_agent", "Médico", "Twin", "Twin"} {
		members = append(members, namedAgent(t, agent.AgentConfig{Name: name}))
	}
	tm := NewTeam(TeamConfig{Context: context.Background(), Members: members})
	for answer, want := range map[string]int{
		"Support":         0,
		"support billing": 1,
		"**Support Billing**, because it handles invoices. Support does not.": 1,
		"I would choose the News Agent.":                                      2,
		"médico":                                                              3,
		"2":                                                                   1,
		"Member 3":                                                            2,
		"6. Twin":                                                             5,
		"Twin":                                                                4,
		"<think>Support? No.</think>Médico":                                   3,
		"Thinking:\n1. Support is wrong\n2. Twin is wrong\n\nFinal answer: News Agent":   2,
		"Thinking:\nSupport or the news agent?\nBoth could do it, Support or News Agent": -1,
		"It is not for Support, but for the Médico":                                      -1,
		"There are 2 options and many other reasons to think about it":                   -1,
		"2 or 3":                   -1,
		"Unsupported, supporting":  -1,
		"9":                        -1,
		"0":                        -1,
		"I can answer that myself": -1,
		"":                         -1,
	} {
		got, ok := tm.selectedMember(answer)
		if ok != (want >= 0) || (ok && got != want) {
			t.Errorf("%q: got %d %v, want %d", answer, got, ok, want)
		}
	}
}

func TestRouteModeRunsTheSelectedMember(t *testing.T) {
	for name, tc := range map[string]struct {
		answers []string
		want    string
		err     error
	}{
		"first":     {answers: []string{"english"}, want: "from english: hola"},
		"second":    {answers: []string{"spanish"}, want: "from spanish: hola"},
		"retry":     {answers: []string{"¡Hola!", "spanish"}, want: "from spanish: hola"},
		"no choice": {answers: []string{"¡Hola!", "¿Qué tal?"}, err: ErrNoMemberSelected},
	} {
		leader := &leaderModel{answers: tc.answers}
		tm := NewTeam(TeamConfig{Context: context.Background(), Mode: RouteMode, Model: leader, Members: []*agent.Agent{
			namedAgent(t, agent.AgentConfig{Name: "english", Role: "Translator"}),
			namedAgent(t, agent.AgentConfig{Name: "spanish", Description: "Speaks Spanish"}),
		}})
		r, err := tm.Run("hola")
		if !errors.Is(err, tc.err) || r.TextContent != tc.want {
			t.Errorf("%s: got %q, %v", name, r.TextContent, err)
		}
		if len(leader.asked) != len(tc.answers) {
			t.Errorf("%s: leader asked %d times", name, len(leader.asked))
		}
		if list := leader.asked[0][0].Content; !strings.Contains(list, "1. english - Translator\n2. spanish - Assistant: Speaks Spanish\n") {
			t.Errorf("%s: member list missing from %s", name, list)
		}
	}
}

func TestRouteModeWithOneMemberNeedsNoChoice(t *testing.T) {
	tm := NewTeam(TeamConfig{Context: context.Background(), Mode: RouteMode, Model: &leaderModel{answers: []string{"whatever"}},
		Members: []*agent.Agent{namedAgent(t, agent.AgentConfig{Name: "only"})}})
	if r, err := tm.Run("hi"); err != nil || r.TextContent != "from only: hi" {
		t.Errorf("got %q, %v", r.TextContent, err)
	}
}

// A paused run must continue in the member the leader selected.
func TestRouteModeContinuesTheSelectedMember(t *testing.T) {
	rt := &refundTool{Toolkit: toolkit.NewToolkit()}
	rt.Name = "Billing"
	rt.RegisterWithOptions("Refund", "Refund an order", rt, rt.Refund, refundParams{}, toolkit.WithConfirmation())
	tm := NewTeam(TeamConfig{Context: context.Background(), Mode: RouteMode, Model: &leaderModel{answers: []string{"billing"}},
		Members: []*agent.Agent{
			namedAgent(t, agent.AgentConfig{Name: "support"}),
			namedAgent(t, agent.AgentConfig{Name: "billing", Tools: []toolkit.Tool{rt}, Model: &memberModel{
				planned: &tools.FunctionCall{Name: "Billing_Refund", Arguments: `{"order":"42"}`}, answer: "billing done",
			}}),
		}})
	resp, err := tm.Run("refund 42")
	if err != nil || resp.Status != models.RunStatusPaused || resp.Requirements[0].MemberAgentName != "billing" {
		t.Fatalf("%+v %v", resp, err)
	}
	if err := resp.Requirements[0].Confirm(); err != nil {
		t.Fatal(err)
	}
	resp, err = tm.ContinueRun(context.Background(), &resp)
	if err != nil || !strings.Contains(resp.TextContent, "billing done") || len(rt.refunded) != 1 {
		t.Errorf("%q %v refunded=%v", resp.TextContent, err, rt.refunded)
	}
}
