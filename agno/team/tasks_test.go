package team

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/tools"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

// planLeader answers the coordination prompt with its plan, and the rest with
// what it was given.
type planLeader struct {
	memberModel
	plan string
}

func (m *planLeader) Invoke(_ context.Context, msgs []models.Message, _ ...models.Option) (*models.MessageResponse, error) {
	if strings.Contains(msgs[0].Content, "Reply only with JSON") {
		return &models.MessageResponse{Role: "assistant", Content: m.plan}, nil
	}
	return &models.MessageResponse{Role: "assistant", Content: "final: " + msgs[len(msgs)-1].Content}, nil
}

// gateModel answers only once every member of the gate is running: members run
// one at a time never get there.
type gateModel struct {
	memberModel
	members int32
	arrived *atomic.Int32
	open    chan struct{}
}

func (m *gateModel) Invoke(ctx context.Context, msgs []models.Message, opts ...models.Option) (*models.MessageResponse, error) {
	if m.arrived.Add(1) == m.members {
		close(m.open)
	}
	select {
	case <-m.open:
		return m.memberModel.Invoke(ctx, msgs, opts...)
	case <-time.After(3 * time.Second):
		return nil, errors.New("the members ran one at a time")
	}
}

// countingModel records how many members run at the same time.
type countingModel struct {
	memberModel
	running, peak *atomic.Int32
}

func (m *countingModel) Invoke(ctx context.Context, msgs []models.Message, opts ...models.Option) (*models.MessageResponse, error) {
	now := m.running.Add(1)
	defer m.running.Add(-1)
	for {
		peak := m.peak.Load()
		if now <= peak || m.peak.CompareAndSwap(peak, now) {
			break
		}
	}
	time.Sleep(30 * time.Millisecond)
	return m.memberModel.Invoke(ctx, msgs, opts...)
}

type panicModel struct{ memberModel }

func (*panicModel) Invoke(context.Context, []models.Message, ...models.Option) (*models.MessageResponse, error) {
	panic("the model broke")
}

func members(t *testing.T, ms map[string]models.AgnoModelInterface, names ...string) []*agent.Agent {
	t.Helper()
	var out []*agent.Agent
	for _, name := range names {
		out = append(out, namedAgent(t, agent.AgentConfig{Context: context.Background(), Name: name, Model: ms[name]}))
	}
	return out
}

func TestAsyncRunsTheMembersAtTheSameTime(t *testing.T) {
	plan := `{"tasks": [{"member": "news", "task": "search the news", "stage": 1}, {"member": "papers", "task": "search the papers", "stage": 1}, {"member": "blogs", "task": "search the blogs", "stage": 1}]}`
	for _, mode := range []TeamMode{CoordinateMode, CollaborateMode} {
		t.Run(string(mode), func(t *testing.T) {
			gate := func(answer string, arrived *atomic.Int32, open chan struct{}) models.AgnoModelInterface {
				return &gateModel{memberModel: memberModel{answer: answer}, members: 3, arrived: arrived, open: open}
			}
			arrived, open := &atomic.Int32{}, make(chan struct{})
			tm := NewTeam(TeamConfig{
				Context: context.Background(), Name: "research", Mode: mode, Async: true,
				Model: &planLeader{plan: plan},
				Members: members(t, map[string]models.AgnoModelInterface{
					"news": gate("news", arrived, open), "papers": gate("papers", arrived, open), "blogs": gate("blogs", arrived, open),
				}, "news", "papers", "blogs"),
			})
			resp, err := tm.Run("what is new in Go?")
			if err != nil {
				t.Fatal(err)
			}
			// The answers reach the leader in the order of the tasks, whatever
			// order the members ended in.
			got := resp.TextContent
			n, p, b := strings.Index(got, "news:"), strings.Index(got, "papers:"), strings.Index(got, "blogs:")
			if n < 0 || p < n || b < p {
				t.Fatalf("answers missing or out of order: %q", got)
			}
		})
	}
}

func TestPlanStagesGiveTheResultsToTheNextStage(t *testing.T) {
	plan := "Here is the plan:\n```json\n" + `{"tasks": [{"member": "writer", "task": "write the post", "stage": 2}, {"member": "Researcher", "task": "find the facts", "stage": 1}]}` + "\n```"
	tm := NewTeam(TeamConfig{
		Context: context.Background(), Name: "blog", Mode: CoordinateMode, Async: true,
		Model: &planLeader{plan: plan},
		Members: members(t, map[string]models.AgnoModelInterface{
			"researcher": &memberModel{answer: "FACTS"}, "writer": &memberModel{answer: "POST"},
		}, "researcher", "writer"),
	})
	resp, err := tm.Run("a post about Go")
	if err != nil {
		t.Fatal(err)
	}
	got := resp.TextContent
	// The writer read the request, its part and what the researcher found.
	for _, want := range []string{"**writer** (task: write the post)", "POST: Request of the user: a post about Go", "Your part of the work: write the post", "FACTS: Request of the user"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	// The order of the plan, not of the stages: writer first.
	if strings.Index(got, "**writer**") > strings.Index(got, "**researcher**") {
		t.Fatalf("the answers should follow the order of the plan:\n%s", got)
	}
}

func TestMaxConcurrencyCapsTheMembersRunning(t *testing.T) {
	running, peak := &atomic.Int32{}, &atomic.Int32{}
	ms := map[string]models.AgnoModelInterface{}
	names := []string{"a", "b", "c", "d", "e"}
	for _, n := range names {
		ms[n] = &countingModel{memberModel: memberModel{answer: n}, running: running, peak: peak}
	}
	tm := NewTeam(TeamConfig{
		Context: context.Background(), Name: "capped", Mode: CollaborateMode, Async: true, MaxConcurrency: 2,
		Model: &planLeader{}, Members: members(t, ms, names...),
	})
	if _, err := tm.Run("go"); err != nil {
		t.Fatal(err)
	}
	if peak.Load() != 2 {
		t.Fatalf("at most 2 members should run at once, and 2 should: peak %d", peak.Load())
	}
}

func TestUnreadablePlanGivesTheRequestToEveryMember(t *testing.T) {
	tm := NewTeam(TeamConfig{
		Context: context.Background(), Name: "desk", Mode: CoordinateMode,
		Model: &planLeader{plan: "I think everyone should help."},
		Members: members(t, map[string]models.AgnoModelInterface{
			"one": &memberModel{answer: "one"}, "two": &memberModel{answer: "two"},
		}, "one", "two"),
	})
	resp, err := tm.Run("help")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.TextContent, "one: help") || !strings.Contains(resp.TextContent, "two: help") {
		t.Fatalf("every member should get the request: %q", resp.TextContent)
	}
}

func TestAMemberThatPanicsFailsOnlyItsTask(t *testing.T) {
	tm := NewTeam(TeamConfig{
		Context: context.Background(), Name: "desk", Mode: CollaborateMode, Async: true, Debug: true,
		Model: &planLeader{},
		Members: members(t, map[string]models.AgnoModelInterface{
			"broken": &panicModel{}, "fine": &memberModel{answer: "fine"},
		}, "broken", "fine"),
	})
	resp, err := tm.Run("go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resp.TextContent, "fine: go") || !strings.Contains(resp.TextContent, "broken") {
		t.Fatalf("the other answer and the failure should reach the leader: %q", resp.TextContent)
	}
}

func refundingAgent(t *testing.T, name, order string) (*agent.Agent, *refundTool) {
	t.Helper()
	rt := &refundTool{Toolkit: toolkit.NewToolkit()}
	rt.Name = "Billing"
	rt.Description = "billing"
	rt.RegisterWithOptions("Refund", "Refund an order", rt, rt.Refund, refundParams{}, toolkit.WithConfirmation())
	a, err := agent.NewAgent(agent.AgentConfig{
		Name:  name,
		Model: &memberModel{planned: &tools.FunctionCall{Name: "Billing_Refund", Arguments: `{"order":"` + order + `"}`}, answer: name + " done"},
		Tools: []toolkit.Tool{rt},
	})
	if err != nil {
		t.Fatal(err)
	}
	return a, rt
}

// Two members pause at the same time: the run asks for one, then the other,
// and answers once both were approved.
func TestAsyncPausesOneMemberAtATime(t *testing.T) {
	first, firstTool := refundingAgent(t, "first", "1")
	second, secondTool := refundingAgent(t, "second", "2")
	tm := NewTeam(TeamConfig{
		Context: context.Background(), Name: "desk", Mode: CollaborateMode, Async: true,
		Model:   &planLeader{},
		Members: []*agent.Agent{first, second},
	})
	resp, err := tm.Run("refund")
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	for resp.Status == models.RunStatusPaused {
		if len(asked) > 2 {
			t.Fatal("the run keeps pausing")
		}
		req := resp.Requirements[0]
		asked = append(asked, req.MemberAgentName)
		if err := req.Confirm(); err != nil {
			t.Fatal(err)
		}
		if resp, err = tm.ContinueRun(context.Background(), &resp); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(asked, ",") != "first,second" {
		t.Fatalf("asked %v", asked)
	}
	if resp.Status != models.RunStatusCompleted || len(firstTool.refunded) != 1 || len(secondTool.refunded) != 1 {
		t.Fatalf("status %s, refunded %v %v", resp.Status, firstTool.refunded, secondTool.refunded)
	}
	if !strings.Contains(resp.TextContent, "refunded 1") || !strings.Contains(resp.TextContent, "refunded 2") {
		t.Fatalf("both answers should reach the leader: %q", resp.TextContent)
	}
}

func TestMemberTimeoutFailsOnlyTheSlowMember(t *testing.T) {
	tm := NewTeam(TeamConfig{
		Context: context.Background(), Name: "desk", Mode: CollaborateMode, Async: true, Debug: true,
		MemberTimeout: 100 * time.Millisecond,
		Model:         &planLeader{},
		Members: members(t, map[string]models.AgnoModelInterface{
			"slow": &blockingModel{started: make(chan struct{})}, "fast": &memberModel{answer: "fast"},
		}, "slow", "fast"),
	})
	start := time.Now()
	resp, err := tm.Run("go")
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("the team waited for the slow member")
	}
	if !strings.Contains(resp.TextContent, "fast: go") || !strings.Contains(resp.TextContent, "slow did not answer within 100ms") {
		t.Fatalf("the leader should get the fast answer and the timeout: %q", resp.TextContent)
	}
}
