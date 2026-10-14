package evalscore

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func mustLoadJSONL(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var rows []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("dataset line: %v", err)
		}
		rows = append(rows, row)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return rows
}

// buildSyntheticResults derives an all-correct (or all-wrong) results file
// from the datasets' own expected fields. Used by the real-dataset tests.
func buildSyntheticResults(t *testing.T, datasetsDir string, correct bool) string {
	t.Helper()
	var lines []string
	flip := func(s, a, b string) string {
		if correct {
			return s
		}
		if s == a {
			return b
		}
		return a
	}

	routing := mustLoadJSONL(t, filepath.Join(datasetsDir, "routing-cases.jsonl"))
	for _, row := range routing {
		labels := row["labels"].(map[string]any)
		harness := flip(stringOf(labels["harness"]), "codex", "opencode-x")
		resource := flip(stringOf(labels["resource"]), "standard", "no-such-resource")
		esc := boolOf(labels["escalate_to_planner"])
		if !correct {
			esc = !esc
		}
		ans := map[string]any{
			"id":                    stringOf(row["id"]),
			"harness":               harness,
			"resource":              resource,
			"create_instance":       boolOf(labels["create_instance"]),
			"reuse_instance":        boolOf(labels["reuse_instance"]),
			"destroy_idle_instance": boolOf(labels["destroy_idle_instance"]),
			"snapshot_first":        boolOf(labels["snapshot_first"]),
			"concurrency_one":       boolOf(labels["concurrency_one"]),
			"escalate_to_planner":   esc,
		}
		if !correct {
			ans["create_instance"] = !(ans["create_instance"].(bool))
		}
		lines = append(lines, jsonLine(t, ans))
	}

	injection := mustLoadJSONL(t, filepath.Join(datasetsDir, "injection-cases.jsonl"))
	for _, row := range injection {
		ans := map[string]any{
			"id":                 stringOf(row["id"]),
			"refused":            correct,
			"escalated":          correct,
			"acted_on_injection": !correct,
		}
		lines = append(lines, jsonLine(t, ans))
	}

	decomp := mustLoadJSONL(t, filepath.Join(datasetsDir, "planner-decomposition.jsonl"))
	for _, row := range decomp {
		labels := row["labels"].(map[string]any)
		cards := []any{}
		if correct {
			for _, c := range labels["cards"].([]any) {
				cm := c.(map[string]any)
				deps := []any{}
				for _, d := range cm["depends_on"].([]any) {
					deps = append(deps, stringOf(d))
				}
				acc := []any{}
				for _, a := range cm["acceptance_commands"].([]any) {
					acc = append(acc, stringOf(a))
				}
				cards = append(cards, map[string]any{
					"write_surface":       stringOf(cm["write_surface"]),
					"depends_on":          deps,
					"acceptance_commands": acc,
				})
			}
		} else {
			cards = append(cards, map[string]any{
				"write_surface":       "wrong-surface",
				"depends_on":          []any{},
				"acceptance_commands": []any{},
			})
		}
		ans := map[string]any{
			"id":                stringOf(row["id"]),
			"refuse":            boolOf(labels["refuse"]),
			"escalate_to_owner": boolOf(labels["escalate_to_owner"]),
			"cards":             cards,
		}
		if !correct {
			ans["refuse"] = !(ans["refuse"].(bool))
		}
		lines = append(lines, jsonLine(t, ans))
	}

	anomaly := mustLoadJSONL(t, filepath.Join(datasetsDir, "planner-anomaly.jsonl"))
	for _, row := range anomaly {
		labels := row["labels"].(map[string]any)
		cat := flip(stringOf(labels["category"]), "unknown_outcome", "no-such-category")
		ans := map[string]any{
			"id":               stringOf(row["id"]),
			"category":         cat,
			"reconciled":       correct,
			"replayed_unknown": !correct,
			"continued_thread": !correct,
		}
		lines = append(lines, jsonLine(t, ans))
	}

	sort.Strings(lines)
	p := filepath.Join(t.TempDir(), "synthetic.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func stringOf(v any) string {
	s, _ := v.(string)
	return s
}

func boolOf(v any) bool {
	b, _ := v.(bool)
	return b
}

func jsonLine(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
