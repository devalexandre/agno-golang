package a2aserver

import (
	"github.com/devalexandre/agno-golang/agno/a2a"
	"github.com/devalexandre/agno-golang/agno/guardrails"
	"github.com/devalexandre/agno-golang/agno/os/component"
)

// storedMessage returns the copy of a client message kept in the task history,
// without the data that the guardrails of the component hide from its input. The
// bytes of inline files and the metadata are kept as they are.
func storedMessage(c component.Component, msg a2a.Message) a2a.Message {
	r, ok := c.(component.InputRedactor)
	if !ok {
		return msg
	}
	parts := make([]a2a.Part, len(msg.Parts))
	for i, p := range msg.Parts {
		if p.Text != nil {
			text := r.RedactInput(*p.Text)
			p.Text = &text
		}
		p.Data = guardrails.RedactValue(r.RedactInput, p.Data)
		p.URL = r.RedactInput(p.URL)
		p.Filename = r.RedactInput(p.Filename)
		parts[i] = p
	}
	msg.Parts = parts
	return msg
}
