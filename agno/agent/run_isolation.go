package agent

import (
	"context"
	"log"

	"github.com/devalexandre/agno-golang/agno/fs"
	"github.com/devalexandre/agno-golang/agno/offload"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

// Run isolation.
//
// An Agent is configuration plus shared state (agentShared). Each run executes
// on its own copy of the Agent, made by fork: the context, session, user,
// per-run options and HITL recorder belong to that copy, so one Agent can serve
// many sessions and users concurrently. Conversation history and session state
// live in the sessionMemory of the run's session.

// fork returns the copy of the agent a run executes on, with the per-run
// options applied, and a function releasing its session.
func (a *Agent) fork(options *RunOptions) (*Agent, func()) {
	a.shared.configMu.RLock()
	run := *a
	run.tools = append([]toolkit.Tool(nil), a.tools...)
	a.shared.configMu.RUnlock()

	run.currentRun = nil
	run.additional_information = append([]string(nil), a.additional_information...)
	if options != nil {
		if options.SessionID != nil {
			run.sessionID = *options.SessionID
		}
		if options.UserID != nil {
			run.userID = *options.UserID
		}
		if options.DebugMode != nil {
			run.debug = *options.DebugMode
		}
		if options.AddHistoryToContext != nil {
			run.addHistoryToMessages = *options.AddHistoryToContext
		}
	}

	if mm, ok := a.model.(*metricsModel); ok {
		run.model = &metricsModel{AgnoModelInterface: mm.AgnoModelInterface, agent: &run, modelType: mm.modelType}
	}
	run.rebindTools(a)
	run.bindRunTools()

	var release func()
	run.session, release = a.shared.sessions.acquire(run.sessionID, run.userID)
	return &run, release
}

// openSession loads the run's session from the DB on first use.
func (a *Agent) openSession() {
	if err := a.loadSession(); err != nil {
		log.Printf("Warning: failed to load session %s: %v", a.sessionID, err)
	}
}

// rebindTools points the tools that refer to the agent `from` at this copy.
func (a *Agent) rebindTools(from *Agent) {
	ownFS := map[*fs.Tools]bool{}
	if from.framework != nil {
		fm := *from.framework
		fm.fsTools = nil
		a.framework = &fm
		for _, t := range from.framework.fsTools {
			ownFS[t] = true
		}
	}
	for i, t := range a.tools {
		a.tools[i] = a.rebindTool(t, from, ownFS)
	}
}

func (a *Agent) rebindTool(t toolkit.Tool, from *Agent, ownFS map[*fs.Tools]bool) toolkit.Tool {
	inner := func(t toolkit.Tool) toolkit.Tool { return a.rebindTool(t, from, ownFS) }
	switch v := t.(type) {
	case *runTool:
		return inner(v.Tool)
	case *ToolWrapper:
		if v.agent == from {
			return &ToolWrapper{Tool: inner(v.Tool), agent: a}
		}
		return t
	case *hitlTool:
		if v.agent == from {
			return &hitlTool{Tool: inner(v.Tool), agent: a}
		}
		return t
	case *fs.Tools:
		if ownFS[v] {
			bound := v.WithScope(a.fsRunScope)
			a.framework.fsTools = append(a.framework.fsTools, bound)
			return bound
		}
		return t
	case *StateManagementToolkit:
		if v.agent == from {
			fresh := NewStateManagementToolkit(a)
			fresh.Toolkit = *v.Toolkit.WithMethodsOf(&fresh.Toolkit)
			return fresh
		}
		return t
	case *toolkit.Toolkit:
		return a.rebindToolkit(v, from)
	}
	if a.framework != nil {
		if fm := a.framework; fm.resultStore != nil {
			if bound, ok := offload.Rebind(t, fm.resultStore, a.offloadScope, inner); ok {
				return bound
			}
		}
		if fm := a.framework; fm.compression != nil {
			ctx := func() context.Context { return a.ctxOrBackground() }
			if bound, ok := fm.compression.Rebind(t, ctx, a.currentRunMetrics, inner); ok {
				return bound
			}
		}
	}
	return t
}

// rebindToolkit rebinds the built-in toolkits that read the agent's session.
func (a *Agent) rebindToolkit(tk *toolkit.Toolkit, from *Agent) toolkit.Tool {
	for _, m := range tk.GetMethods() {
		var fresh toolkit.Tool
		switch r := m.Receiver.(type) {
		case *ReadChatHistoryToolkit:
			if r.agent == from {
				fresh = NewReadChatHistoryTool(a)
			}
		case *UpdateKnowledgeToolkit:
			if r.agent == from {
				fresh = NewUpdateKnowledgeTool(a)
			}
		case *ReadToolCallHistoryToolkit:
			if r.agent == from {
				fresh = NewReadToolCallHistoryTool(a)
			}
		case *StateManagementToolkit:
			if r.agent == from {
				fresh = NewStateManagementToolkit(a).GetTool()
			}
		}
		if f, ok := fresh.(*toolkit.Toolkit); ok {
			return tk.WithMethodsOf(f)
		}
		return tk // one receiver per toolkit
	}
	return tk
}
