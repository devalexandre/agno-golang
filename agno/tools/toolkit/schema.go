package toolkit

// RequiredParams returns the "required" list of a tool schema. A schema built
// from a Go struct holds a []string, while one that came from JSON, such as the
// schema of an MCP tool, holds a []interface{}.
func RequiredParams(schema map[string]interface{}) []string {
	switch v := schema["required"].(type) {
	case []string:
		return v
	case []interface{}:
		names := make([]string, 0, len(v))
		for _, item := range v {
			if name, ok := item.(string); ok {
				names = append(names, name)
			}
		}
		return names
	}
	return nil
}

// MethodDescription returns what a model should read about one method of a
// tool: the description of the method or, when it has none, of the whole tool.
func MethodDescription(t Tool, methodName string) string {
	if desc := t.GetDescriptionOfMethod(methodName); desc != "" {
		return desc
	}
	return t.GetDescription()
}
