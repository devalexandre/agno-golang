package guardrails

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
)

// RedactValue applies redact to every text inside a decoded JSON value, map keys
// included, and returns the result without changing the original. A number that
// has to be hidden becomes a string.
func RedactValue(redact func(string) string, value interface{}) interface{} {
	switch v := value.(type) {
	case string:
		return redact(v)
	case []string:
		out := make([]string, len(v))
		for i := range v {
			out[i] = redact(v[i])
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(v))
		for i := range v {
			out[i] = RedactValue(redact, v[i])
		}
		return out
	case map[string]interface{}:
		if v == nil {
			return v
		}
		out := make(map[string]interface{}, len(v))
		for k, item := range v {
			out[redact(k)] = RedactValue(redact, item)
		}
		return out
	case float64:
		return redactNumber(redact, value, strconv.FormatFloat(v, 'f', -1, 64))
	case int:
		return redactNumber(redact, value, strconv.Itoa(v))
	case int64:
		return redactNumber(redact, value, strconv.FormatInt(v, 10))
	case json.Number:
		return redactNumber(redact, value, v.String())
	}
	return value
}

func redactNumber(redact func(string) string, value interface{}, text string) interface{} {
	if redacted := redact(text); redacted != text {
		return redacted
	}
	return value
}

// RedactJSON applies RedactValue to a JSON document. A text that is not valid
// JSON is redacted as a whole, and one with nothing to hide is returned as is.
func RedactJSON(redact func(string) string, document string) string {
	if !json.Valid([]byte(document)) {
		return redact(document)
	}
	var value interface{}
	decoder := json.NewDecoder(strings.NewReader(document))
	decoder.UseNumber() // keep large numbers exact
	if err := decoder.Decode(&value); err != nil {
		return redact(document)
	}
	redacted := RedactValue(redact, value)
	if reflect.DeepEqual(redacted, value) {
		return document
	}
	b, err := json.Marshal(redacted)
	if err != nil {
		return redact(document)
	}
	return string(b)
}
