package opsmcp

// ToolAnnotations is the MCP 2025-06-18 tool annotations object. Every hint
// is always serialized so clients never depend on the spec defaults.
type ToolAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint"`
	DestructiveHint bool `json:"destructiveHint"`
	IdempotentHint  bool `json:"idempotentHint"`
	OpenWorldHint   bool `json:"openWorldHint"`
}

// ToolDefinition describes one stdio MCP tool.
type ToolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema map[string]any  `json:"inputSchema"`
	Annotations ToolAnnotations `json:"annotations"`
}

func stringSchema() map[string]any { return map[string]any{"type": "string", "minLength": 1} }

func objectSchema(required []string, properties map[string]any) map[string]any {
	schema := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

// ToolTable lists the homelab-ops-mcp tools. Read tools carry
// readOnlyHint=true; destroy_worker, cancel_run and rollback_vm101 carry
// destructiveHint=true.
func ToolTable() []ToolDefinition {
	readOnly := ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true}
	write := ToolAnnotations{IdempotentHint: true}
	destructive := ToolAnnotations{DestructiveHint: true, IdempotentHint: true}
	return []ToolDefinition{
		{Name: "create_worker", Description: "Create a worker instance (idempotent per card step).", InputSchema: objectSchema(
			[]string{"profile", "card_id", "idempotency_key"},
			map[string]any{"profile": stringSchema(), "card_id": stringSchema(), "idempotency_key": stringSchema()},
		), Annotations: write},
		{Name: "list_workers", Description: "List worker instances.", InputSchema: objectSchema(nil, map[string]any{}), Annotations: readOnly},
		{Name: "get_worker", Description: "Get one worker instance.", InputSchema: objectSchema(
			[]string{"vmid"}, map[string]any{"vmid": map[string]any{"type": "integer", "minimum": DynamicVMIDMin, "maximum": DynamicVMIDMax}},
		), Annotations: readOnly},
		{Name: "destroy_worker", Description: "Destroy a guarded worker instance.", InputSchema: objectSchema(
			[]string{"vmid", "card_id", "idempotency_key"},
			map[string]any{"vmid": map[string]any{"type": "integer"}, "card_id": stringSchema(), "idempotency_key": stringSchema()},
		), Annotations: destructive},
		{Name: "reconcile_worker", Description: "Settle an uncertain instance operation by reading the platform record.", InputSchema: objectSchema(
			[]string{"card_id", "idempotency_key"}, map[string]any{"card_id": stringSchema(), "idempotency_key": stringSchema()},
		), Annotations: readOnly},
		{Name: "snapshot_vm101", Description: "Snapshot VM101.", InputSchema: objectSchema(
			[]string{"card_id", "idempotency_key", "label"},
			map[string]any{"card_id": stringSchema(), "idempotency_key": stringSchema(), "label": stringSchema()},
		), Annotations: write},
		{Name: "rollback_vm101", Description: "Roll back VM101 (needs explicit confirmation).", InputSchema: objectSchema(
			[]string{"card_id", "idempotency_key", "snapshot", "confirm", "confirmation"},
			map[string]any{"card_id": stringSchema(), "idempotency_key": stringSchema(), "snapshot": stringSchema(), "confirm": map[string]any{"type": "boolean"}, "confirmation": stringSchema()},
		), Annotations: destructive},
		{Name: "start_run", Description: "Start a run through SSH to the forced command.", InputSchema: objectSchema(
			[]string{"host", "harness", "repo", "base_ref", "objective_file", "card_id", "idempotency_key"},
			map[string]any{"host": stringSchema(), "harness": stringSchema(), "repo": stringSchema(), "base_ref": stringSchema(), "objective_file": stringSchema(), "card_id": stringSchema(), "idempotency_key": stringSchema()},
		), Annotations: write},
		{Name: "get_run", Description: "Get one run record.", InputSchema: objectSchema(
			[]string{"run_id"}, map[string]any{"run_id": stringSchema()},
		), Annotations: readOnly},
		{Name: "tail_run", Description: "Read structured run status events; raw logs remain on the worker.", InputSchema: objectSchema(
			[]string{"run_id"}, map[string]any{"run_id": stringSchema(), "lines": map[string]any{"type": "integer"}},
		), Annotations: readOnly},
		{Name: "cancel_run", Description: "Cancel a run.", InputSchema: objectSchema(
			[]string{"run_id", "card_id", "idempotency_key"},
			map[string]any{"run_id": stringSchema(), "card_id": stringSchema(), "idempotency_key": stringSchema()},
		), Annotations: destructive},
		{Name: "collect_run", Description: "Read a finished run’s completion metadata (no bundle export).", InputSchema: objectSchema(
			[]string{"run_id", "card_id", "idempotency_key"}, map[string]any{"run_id": stringSchema(), "card_id": stringSchema(), "idempotency_key": stringSchema()},
		), Annotations: readOnly},
		{Name: "reconcile_run", Description: "Settle an uncertain run by reading the run record.", InputSchema: objectSchema(
			[]string{"card_id", "idempotency_key"}, map[string]any{"card_id": stringSchema(), "idempotency_key": stringSchema()},
		), Annotations: readOnly},
	}
}
