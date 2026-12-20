package team

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"sync"

	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/utils"
)

// memberTask is the part of a request given to one member. Tasks of the same
// stage do not depend on each other; a task sees the results of the stages
// before its own.
type memberTask struct {
	Member int
	Task   string
	Stage  int
}

type taskState int

const (
	taskTodo taskState = iota
	taskDone
	taskPaused
)

// taskResult is how a task ended: done, with an answer or an error, or paused
// waiting for a person.
type taskResult struct {
	State taskState
	Resp  models.RunResponse
	Err   error
}

// everyMember gives the whole request to every member, at once.
func (t *Team) everyMember(prompt string) []memberTask {
	tasks := make([]memberTask, len(t.members))
	for i := range t.members {
		tasks[i] = memberTask{Member: i, Task: prompt, Stage: 1}
	}
	return tasks
}

// plan is how the leader answers the coordination prompt.
type plan struct {
	Tasks []struct {
		Member string `json:"member"`
		Task   string `json:"task"`
		Stage  int    `json:"stage"`
	} `json:"tasks"`
}

// planTasks reads the tasks of the leader's plan. A plan that cannot be read,
// or names no member, gives the whole request to every member.
func (t *Team) planTasks(answer, prompt string) []memberTask {
	_, answer = utils.ExtractThink(answer)
	start, end := strings.Index(answer, "{"), strings.LastIndex(answer, "}")
	var p plan
	if start < 0 || end < start || json.Unmarshal([]byte(answer[start:end+1]), &p) != nil {
		return t.everyMember(prompt)
	}
	var tasks []memberTask
	for _, pt := range p.Tasks {
		member, ok := t.memberNamed(pt.Member)
		if !ok {
			continue
		}
		task := strings.TrimSpace(pt.Task)
		if task == "" {
			task = prompt
		}
		tasks = append(tasks, memberTask{Member: member, Task: task, Stage: max(pt.Stage, 1)})
	}
	if len(tasks) == 0 {
		return t.everyMember(prompt)
	}
	return tasks
}

// memberNamed finds the member a plan names.
func (t *Team) memberNamed(name string) (int, bool) {
	name = strings.TrimSpace(name)
	for i, m := range t.members {
		if strings.EqualFold(m.GetName(), name) {
			return i, true
		}
	}
	return t.selectedMember(name)
}

// stages groups the tasks by stage, in the order the stages run.
func stages(tasks []memberTask) [][]int {
	byStage := map[int][]int{}
	var order []int
	for i, task := range tasks {
		if _, ok := byStage[task.Stage]; !ok {
			order = append(order, task.Stage)
		}
		byStage[task.Stage] = append(byStage[task.Stage], i)
	}
	slices.Sort(order)
	out := make([][]int, len(order))
	for i, s := range order {
		out[i] = byStage[s]
	}
	return out
}

// runTasks runs the tasks that are not done, stage by stage. With Async the
// tasks of a stage run at the same time, at most MaxConcurrency of them;
// otherwise one after the other. A stage ends when all its tasks ended: a task
// that paused stops the run there, with the other paused tasks of the stage
// waiting their turn. It returns the first pause, in the order of the tasks.
func (t *Team) runTasks(ctx context.Context, prompt string, tasks []memberTask, results []taskResult) *memberPause {
	for _, stage := range stages(tasks) {
		if ctx.Err() != nil {
			return nil
		}
		var todo []int
		for _, i := range stage {
			if results[i].State == taskTodo {
				todo = append(todo, i)
			}
		}
		// The inputs are built before any task of the stage runs: a task reads
		// the results of the stages before, never of its own.
		inputs := make(map[int]string, len(todo))
		for _, i := range todo {
			inputs[i] = taskInput(t, prompt, tasks, results, i)
		}
		if t.async && len(todo) > 1 {
			t.runConcurrently(ctx, tasks, results, todo, inputs)
		} else {
			for _, i := range todo {
				t.runTask(ctx, tasks[i], &results[i], inputs[i])
				if results[i].State == taskPaused {
					break
				}
			}
		}
		for _, i := range stage {
			if results[i].State == taskPaused {
				return &memberPause{
					state: &teamPausedRun{
						Prompt: prompt, MemberIndex: tasks[i].Member,
						Task: i, Tasks: tasks, Results: results,
					},
					memberResp: results[i].Resp,
				}
			}
		}
	}
	return nil
}

// runConcurrently runs tasks in goroutines. Each writes only its own result;
// when the run is cancelled, the tasks not started yet do not start.
func (t *Team) runConcurrently(ctx context.Context, tasks []memberTask, results []taskResult, todo []int, inputs map[int]string) {
	limit := t.maxConcurrency
	if limit <= 0 || limit > len(todo) {
		limit = len(todo)
	}
	slots := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for _, i := range todo {
		wg.Go(func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				return
			}
			t.runTask(ctx, tasks[i], &results[i], inputs[i])
		})
	}
	wg.Wait()
}

// runTask runs one task. A member that panics fails its task, not the team.
func (t *Team) runTask(ctx context.Context, task memberTask, result *taskResult, input string) {
	if ctx.Err() != nil {
		return
	}
	member := t.members[task.Member]
	defer func() {
		if r := recover(); r != nil {
			*result = taskResult{State: taskDone, Err: fmt.Errorf("member %s panicked: %v\n%s", member.GetName(), r, debug.Stack())}
		}
	}()
	runCtx := ctx
	if t.memberTimeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeoutCause(ctx, t.memberTimeout,
			fmt.Errorf("member %s did not answer within %s", member.GetName(), t.memberTimeout))
		defer cancel()
	}
	observeStart(ctx, member, task.Task)
	resp, err := t.runMember(runCtx, member, input)
	switch {
	case err != nil:
		if ctx.Err() != nil {
			return // cancelled: the run ends, the task is not done
		}
		if cause := context.Cause(runCtx); cause != nil {
			err = cause // the member ran out of time; the others go on
		}
		*result = taskResult{State: taskDone, Err: err}
	case resp.Status == models.RunStatusPaused:
		*result = taskResult{State: taskPaused, Resp: resp}
	default:
		*result = taskResult{State: taskDone, Resp: resp}
		observeMember(ctx, member, resp)
	}
}

// taskInput is what a member reads: the request alone when its task is the
// whole request and nothing came before it; otherwise the request, its own part
// and what the teammates of the earlier stages found.
func taskInput(t *Team, prompt string, tasks []memberTask, results []taskResult, i int) string {
	var earlier []string
	for j, task := range tasks {
		if task.Stage < tasks[i].Stage && results[j].State == taskDone && results[j].Err == nil {
			earlier = append(earlier, t.labelled(task, prompt, results[j].Resp))
		}
	}
	if tasks[i].Task == prompt && len(earlier) == 0 {
		return prompt
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Request of the user: %s\n\nYour part of the work: %s", prompt, tasks[i].Task)
	if len(earlier) > 0 {
		fmt.Fprintf(&b, "\n\nWhat your teammates already found:\n\n%s", strings.Join(earlier, "\n\n---\n\n"))
	}
	return b.String()
}

// labelled names the member, and its task when it was a part of the request.
func (t *Team) labelled(task memberTask, prompt string, resp models.RunResponse) string {
	name := t.members[task.Member].GetName()
	if task.Task == prompt {
		return fmt.Sprintf("**%s Response:**\n%s", name, resp.TextContent)
	}
	return fmt.Sprintf("**%s** (task: %s):\n%s", name, task.Task, resp.TextContent)
}

// taskResponses are the answers for the leader, in the order of the tasks,
// whatever order they ended in.
func (t *Team) taskResponses(prompt string, tasks []memberTask, results []taskResult) []string {
	var out []string
	for i, task := range tasks {
		r := results[i]
		member := t.members[task.Member]
		switch {
		case r.State != taskDone:
		case r.Err != nil:
			if t.debug {
				out = append(out, fmt.Sprintf("Member %d (%s) error: %v", task.Member+1, member.GetName(), r.Err))
			}
		case task.Task != prompt:
			out = append(out, t.labelled(task, prompt, r.Resp))
		default:
			out = t.appendMemberResponse(out, member, r.Resp)
		}
	}
	return out
}
