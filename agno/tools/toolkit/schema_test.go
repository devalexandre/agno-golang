package toolkit

import (
	"slices"
	"testing"
)

func TestRequiredParams(t *testing.T) {
	for _, c := range []struct {
		in   interface{}
		want []string
	}{
		{[]string{"a", "b"}, []string{"a", "b"}},
		{[]interface{}{"a", "b"}, []string{"a", "b"}},
		{[]interface{}{"a", 1}, []string{"a"}},
		{"a", nil},
		{nil, nil},
	} {
		if got := RequiredParams(map[string]interface{}{"required": c.in}); !slices.Equal(got, c.want) {
			t.Errorf("%v: got %v, want %v", c.in, got, c.want)
		}
	}
}

// noMethodText is a tool whose methods have no description.
type noMethodText struct{ Tool }

func (noMethodText) GetDescriptionOfMethod(string) string { return "" }

func TestMethodDescription(t *testing.T) {
	tk := NewToolkit()
	tk.Name, tk.Description = "Shop", "the whole toolkit"
	f := func(struct{}) (string, error) { return "", nil }
	tk.Register("Find", "finds one order", &tk, f, struct{}{})
	if got := MethodDescription(&tk, "Shop_Find"); got != "finds one order" {
		t.Errorf("got %q", got)
	}
	if got := MethodDescription(noMethodText{&tk}, "Shop_Find"); got != "the whole toolkit" {
		t.Errorf("got %q", got)
	}
}
