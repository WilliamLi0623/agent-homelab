package mcp

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestToolAnnotationsExactContent(t *testing.T) {
	type hints struct{ readOnly, destructive, idempotent, openWorld bool }
	want := map[string]hints{
		"get_task":                    {readOnly: true, idempotent: true},
		"get_task_by_idempotency_key": {readOnly: true, idempotent: true},
		"list_tasks":                  {readOnly: true, idempotent: true},
		"list_task_attempts":          {readOnly: true, idempotent: true},
		"get_task_events":             {readOnly: true, idempotent: true},
		"submit_task":                 {idempotent: true},
		"continue_task":               {idempotent: true},
		"send_message":                {},
		"cancel_task":                 {destructive: true, idempotent: true, openWorld: true},
		"retry_task":                  {},
		"start_attempt":               {},
		"dispatch_task":               {},
	}
	tools := NewServer(nil).Tools()
	if len(tools) != len(want) {
		t.Fatalf("tool count = %d, want %d", len(tools), len(want))
	}
	for _, tool := range tools {
		expected, ok := want[tool.Name]
		if !ok {
			t.Fatalf("unexpected tool %q", tool.Name)
		}
		if tool.Annotations == nil {
			t.Fatalf("%s has no annotations", tool.Name)
		}
		got := hints{tool.Annotations.ReadOnlyHint, tool.Annotations.DestructiveHint, tool.Annotations.IdempotentHint, tool.Annotations.OpenWorldHint}
		if got != expected {
			t.Errorf("%s annotations = %+v, want %+v", tool.Name, got, expected)
		}
	}
}

func TestToolAnnotationsWireShapeFollowsMCP20250618(t *testing.T) {
	encoded, err := json.Marshal(toolsListResult{Tools: NewServer(nil).Tools()})
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Tools []map[string]json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, tool := range decoded.Tools {
		var name string
		_ = json.Unmarshal(tool["name"], &name)
		var annotations map[string]any
		if err := json.Unmarshal(tool["annotations"], &annotations); err != nil {
			t.Fatalf("%s: annotations missing or not an object: %v", name, err)
		}
		keys := make([]string, 0, len(annotations))
		for key, value := range annotations {
			if _, isBool := value.(bool); !isBool {
				t.Errorf("%s: annotation %s = %v, want boolean", name, key, value)
			}
			keys = append(keys, key)
		}
		// Explicit false values are emitted so clients never rely on spec defaults
		// (the spec default for destructiveHint and openWorldHint is true).
		wantKeys := map[string]bool{"readOnlyHint": true, "destructiveHint": true, "idempotentHint": true, "openWorldHint": true}
		if len(keys) != len(wantKeys) {
			t.Errorf("%s: annotation keys = %v", name, keys)
		}
		for _, key := range keys {
			if !wantKeys[key] {
				t.Errorf("%s: unexpected annotation key %s", name, key)
			}
		}
		externalStop := name == "cancel_task"
		if annotations["destructiveHint"] != externalStop || annotations["openWorldHint"] != externalStop {
			t.Errorf("%s: external destructive effect hints differ: %v", name, annotations)
		}
	}
}

func TestToolNamesMatchToolTable(t *testing.T) {
	server := NewServer(nil)
	var want []string
	for _, tool := range server.Tools() {
		want = append(want, tool.Name)
	}
	if !reflect.DeepEqual(server.ToolNames(), want) {
		t.Fatalf("ToolNames() = %v, want %v", server.ToolNames(), want)
	}
}
