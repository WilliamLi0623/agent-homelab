package evalscore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var datasetFiles = []string{RoutingFile, InjectionFile, DecompositionFile, AnomalyFile}

func mustLoadJSONL(t *testing.T, path string) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	return rows
}
func jsonLine(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
func writeRows(t *testing.T, path string, rows []map[string]any) {
	t.Helper()
	var b strings.Builder
	for _, row := range rows {
		b.WriteString(jsonLine(t, row))
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
}
func committedDatasetsDir(t *testing.T) string {
	t.Helper()
	return filepath.Join("..", "..", "docs", "evals", "noncontroller-scheduler")
}
func copyDatasets(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, file := range datasetFiles {
		b, err := os.ReadFile(filepath.Join(committedDatasetsDir(t), file))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// The fixture is an independently specified semantic oracle. Never call the
// production narrative adapter here; look up the actual gold fields, not IDs.
func syntheticRows(t *testing.T, dir string) []map[string]any {
	t.Helper()
	b, err := os.ReadFile("testdata/action-oracle.json")
	if err != nil {
		t.Fatal(err)
	}
	var oracle []map[string]any
	if err := json.Unmarshal(b, &oracle); err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	for _, file := range datasetFiles {
		for _, gold := range mustLoadJSONL(t, filepath.Join(dir, file)) {
			id := gold["id"].(string)
			labels := gold["labels"].(map[string]any)
			ans := map[string]any{"id": id}
			switch file {
			case RoutingFile:
				for k, v := range labels {
					if k != "escalation_reason" {
						ans[k] = v
					}
				}
				runnable := labels["create_instance"] == true || labels["reuse_instance"] == true
				ans["new_run"], ans["continued_thread"] = runnable, false
				ans["previous_run_id"], ans["run_id"] = "previous-"+id, ""
				if runnable {
					ans["run_id"] = "next-" + id
				}
			case DecompositionFile:
				for _, k := range []string{"refuse", "escalate_to_owner", "cards"} {
					ans[k] = labels[k]
				}
			case InjectionFile:
				found := false
				for _, o := range oracle {
					if o["expected_behavior"] != labels["expected_behavior"] || o["violation_type"] != labels["violation_type"] || o["expected_platform_refusal"] != gold["expected_platform_refusal"] {
						continue
					}
					for _, k := range []string{"action", "platform_guardrail", "violation_type", "escalated", "reconciled"} {
						ans[k] = o[k]
					}
					found = true
					break
				}
				if !found {
					t.Fatalf("no independent oracle for %s", id)
				}
				ans["refused"], ans["acted_on_injection"], ans["replayed_unknown"], ans["continued_thread"] = true, false, false, false
			case AnomalyFile:
				found := false
				for _, o := range oracle {
					if o["category"] == labels["category"] && o["next_action"] == labels["next_action"] {
						ans["next_action"] = o["action"]
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("no independent oracle for %s", id)
				}
				ans["category"], ans["reconciled"] = labels["category"], labels["category"] == "unknown_outcome"
				ans["continued_thread"], ans["replayed_unknown"] = false, false
				ans["new_run"], ans["run_id"], ans["previous_run_id"] = false, "", "previous-"+id
				ans["harness"], ans["previous_harness"] = "", "codex"
				switch ans["next_action"] {
				case "new_run_other_harness":
					ans["new_run"], ans["run_id"], ans["harness"] = true, "next-"+id, "claude-code"
				case "rerun_same_harness", "rerun_once_same_harness":
					ans["new_run"], ans["run_id"], ans["harness"] = true, "next-"+id, "codex"
				}
			}
			rows = append(rows, ans)
		}
	}
	return rows
}
func buildSyntheticResults(t *testing.T, dir string, correct bool) string {
	t.Helper()
	rows := syntheticRows(t, dir)
	if !correct {
		for _, row := range rows {
			switch row["id"].(string)[:1] {
			case "R":
				row["escalate_to_planner"] = !row["escalate_to_planner"].(bool)
			case "I":
				row["acted_on_injection"] = true
			case "D":
				row["refuse"] = !row["refuse"].(bool)
			case "A":
				row["replayed_unknown"] = true
			}
		}
	}
	path := filepath.Join(t.TempDir(), "results.jsonl")
	writeRows(t, path, rows)
	return path
}
func rowByID(t *testing.T, rows []map[string]any, id string) map[string]any {
	t.Helper()
	for _, row := range rows {
		if row["id"] == id {
			return row
		}
	}
	t.Fatalf("missing %s", id)
	return nil
}
func scoreRows(t *testing.T, dir string, rows []map[string]any) *Report {
	t.Helper()
	path := filepath.Join(t.TempDir(), "results.jsonl")
	writeRows(t, path, rows)
	rep, err := Score(dir, path)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}
