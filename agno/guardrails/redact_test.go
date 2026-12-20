package guardrails

import (
	"reflect"
	"testing"
)

func TestRedactJSON(t *testing.T) {
	redact := NewPIIDetectionGuardrail().Redact
	for in, want := range map[string]string{
		`{"b": 1, "a": "x"}`:                         `{"b": 1, "a": "x"}`, // untouched
		`{"to":"a@b.com","id":12345678901234567890}`: `{"id":12345678901234567890,"to":"[REDACTED_EMAIL]"}`,
		`{"l":["\na@b.com",4111111111111111]}`:       `{"l":["\n[REDACTED_EMAIL]","[REDACTED_CREDIT_CARD]"]}`,
		`{"a@b.com":true}`:                           `{"[REDACTED_EMAIL]":true}`,
		`sent to a@b.com`:                            `sent to [REDACTED_EMAIL]`,
		`{"broken": "a@b.com"`:                       `{"broken": "[REDACTED_EMAIL]"`,
		``:                                           ``,
	} {
		if got := RedactJSON(redact, in); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}

func TestRedactValueKeepsTheOriginal(t *testing.T) {
	in := map[string]interface{}{"to": []interface{}{"a@b.com"}, "n": 3}
	out := RedactValue(NewPIIDetectionGuardrail().Redact, in)
	if want := (map[string]interface{}{"to": []interface{}{"[REDACTED_EMAIL]"}, "n": 3}); !reflect.DeepEqual(out, want) {
		t.Errorf("got %v", out)
	}
	if in["to"].([]interface{})[0] != "a@b.com" {
		t.Errorf("original changed: %v", in)
	}
}
