package client

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

type orderedParams struct {
	Zeta  string `json:"zeta" description:"last"`
	Alpha string `json:"alpha" description:"first" required:"true"`
	Mid   int    `json:"mid" description:"middle"`
	Beta  bool   `json:"beta" description:"second"`
}

// The tool schema sent to Ollama must be the same on every request.
func TestPrepareToolsKeepsPropertyOrder(t *testing.T) {
	tk := toolkit.NewToolkit()
	tk.Name = "ordered"
	tk.Register("run", "runs", &tk, func(context.Context, orderedParams) (string, error) { return "", nil }, orderedParams{})

	for i := 0; i < 50; i++ {
		tools, _, _ := (&Client{}).prepareTools([]toolkit.Tool{&tk})
		if len(tools) != 1 {
			t.Fatalf("got %d tools, want 1", len(tools))
		}
		var names []string
		for name := range tools[0].Function.Parameters.Properties.All() {
			names = append(names, name)
		}
		got, _ := json.Marshal(names)
		if want := `["alpha","beta","mid","zeta"]`; string(got) != want {
			t.Fatalf("property order = %s, want %s", got, want)
		}
	}
}
