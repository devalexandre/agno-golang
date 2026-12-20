package v2

// RedactInput removes from text what the input guardrails of any agent or team in
// the workflow would hide, including those in branches that may not run. It is
// meant for storing the input of a run. Agents used inside function steps are not
// visible to the workflow, so their guardrails are not applied.
func (w *Workflow) RedactInput(text string) string {
	return redactSteps(w.Steps, text)
}

func redactSteps(steps interface{}, text string) string {
	redact := func(executor interface{}) {
		if r, ok := executor.(interface{ RedactInput(string) string }); ok {
			text = r.RedactInput(text)
		}
	}
	switch s := steps.(type) {
	case []*Step:
		for _, step := range s {
			text = redactSteps(step, text)
		}
	case []interface{}:
		for _, step := range s {
			text = redactSteps(step, text)
		}
	case *Step:
		if s != nil {
			redact(s.Agent)
			redact(s.Team)
		}
	case *Steps:
		text = redactSteps(s.StepList, text)
	case *Loop:
		text = redactSteps(s.Steps, text)
	case *Parallel:
		text = redactSteps(s.Steps, text)
	case *Condition:
		text = redactSteps(s.Else, redactSteps(s.Then, text))
	case *Router:
		for _, route := range s.Routes {
			text = redactSteps(route, text)
		}
		text = redactSteps(s.DefaultRoute, text)
	default:
		redact(s) // a nested workflow, agent or team
	}
	return text
}
