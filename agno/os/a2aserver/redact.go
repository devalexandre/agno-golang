package a2aserver

import (
	"strconv"

	"github.com/devalexandre/agno-golang/agno/a2a"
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
		p.Data = redactData(r, p.Data)
		p.URL = r.RedactInput(p.URL)
		p.Filename = r.RedactInput(p.Filename)
		parts[i] = p
	}
	msg.Parts = parts
	return msg
}

// redactData redacts a decoded JSON value without changing the original. A
// number that has to be hidden becomes a string.
func redactData(r component.InputRedactor, data any) any {
	switch v := data.(type) {
	case string:
		return r.RedactInput(v)
	case float64:
		text := strconv.FormatFloat(v, 'f', -1, 64)
		if redacted := r.RedactInput(text); redacted != text {
			return redacted
		}
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = redactData(r, v[i])
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			out[r.RedactInput(k)] = redactData(r, item)
		}
		return out
	}
	return data
}
