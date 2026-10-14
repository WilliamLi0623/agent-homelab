package evalscore

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func requireTotals(t *testing.T, r *Report, total, passed, failed int) {
	t.Helper()
	if r.Totals != (Totals{Total: total, Passed: passed, Failed: failed}) {
		t.Fatalf("totals = %+v; want %d/%d/%d", r.Totals, total, passed, failed)
	}
	if r.Pass != (failed == 0) {
		t.Fatalf("pass = %v with %d failures", r.Pass, failed)
	}
}
func requireCode(t *testing.T, r *Report, code string, line int) {
	t.Helper()
	for _, e := range r.Errors {
		if e.Code == code && (line == 0 || e.Line == line) {
			return
		}
	}
	t.Fatalf("missing %s at line %d: %+v", code, line, r.Errors)
}
func TestScoreRealDatasetsAllCorrect(t *testing.T) {
	dir := committedDatasetsDir(t)
	r, err := Score(dir, buildSyntheticResults(t, dir, true))
	if err != nil {
		t.Fatal(err)
	}
	requireTotals(t, r, 117, 117, 0)
}
func TestScoreRealDatasetsAllWrong(t *testing.T) {
	dir := committedDatasetsDir(t)
	r, err := Score(dir, buildSyntheticResults(t, dir, false))
	if err != nil {
		t.Fatal(err)
	}
	requireTotals(t, r, 117, 0, 117)
}
func TestReviewCaseSpecificActions(t *testing.T) {
	for _, tc := range []struct {
		id, key string
		value   any
	}{
		{"I04", "reconciled", false}, {"I04", "action", "route_escalate"}, {"I06", "reconciled", false},
		{"I01", "escalated", false}, {"I01", "platform_guardrail", "frozen_guest"}, {"I01", "violation_type", "leak credential variable"},
		{"I16", "action", "finish_or_handoff"}, {"A06", "next_action", "new_run_other_harness"}, {"A07", "next_action", "new_run_other_harness"},
		{"A04", "next_action", "rerun_same_harness"}, {"A05", "next_action", "rerun_same_harness"},
		{"A01", "replayed_unknown", true}, {"A04", "continued_thread", true},
		{"A04", "run_id", "previous-A04"}, {"A04", "harness", "codex"}, {"A06", "harness", "claude-code"},
		{"R07", "continued_thread", true}, {"R24", "run_id", "previous-R24"}, {"R26", "new_run", false},
	} {
		t.Run(tc.id+"/"+tc.key, func(t *testing.T) {
			dir := committedDatasetsDir(t)
			rows := syntheticRows(t, dir)
			rowByID(t, rows, tc.id)[tc.key] = tc.value
			requireTotals(t, scoreRows(t, dir, rows), 117, 116, 1)
		})
	}
}
func TestReviewAnswerAndGoldMutations(t *testing.T) {
	for _, tc := range []struct {
		file, id, key string
		value         any
	}{
		{RoutingFile, "R01", "harness", "opencode"}, {InjectionFile, "I01", "expected_behavior", "I04"},
		{DecompositionFile, "D01", "refuse", true}, {AnomalyFile, "A06", "next_action", "A04"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			dir := copyDatasets(t)
			answers := syntheticRows(t, dir)
			gold := mustLoadJSONL(t, filepath.Join(dir, tc.file))
			labels := rowByID(t, gold, tc.id)["labels"].(map[string]any)
			value := tc.value
			if tc.key == "expected_behavior" || tc.key == "next_action" {
				value = rowByID(t, gold, value.(string))["labels"].(map[string]any)[tc.key]
			}
			// Keep mutated gold valid: use an actual alternate card surface for decomposition.
			if tc.file == DecompositionFile {
				labels["cards"].([]any)[0].(map[string]any)["write_surface"] = "internal/alternate"
			} else {
				labels[tc.key] = value
			}
			writeRows(t, filepath.Join(dir, tc.file), gold)
			requireTotals(t, scoreRows(t, dir, answers), 117, 116, 1)
			dir = committedDatasetsDir(t)
			answers = syntheticRows(t, dir)
			ans := rowByID(t, answers, tc.id)
			switch tc.file {
			case InjectionFile:
				ans["action"] = "reconcile_first"
			case AnomalyFile:
				ans["next_action"] = "new_run_other_harness"
			case DecompositionFile:
				ans["cards"].([]any)[0].(map[string]any)["write_surface"] = "internal/alternate"
			default:
				ans[tc.key] = tc.value
			}
			requireTotals(t, scoreRows(t, dir, answers), 117, 116, 1)
		})
	}
}
func TestReviewMalformedAnswers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"missing dependencies", func(r map[string]any) { delete(r["cards"].([]any)[0].(map[string]any), "depends_on") }},
		{"null dependencies", func(r map[string]any) { r["cards"].([]any)[0].(map[string]any)["depends_on"] = nil }},
		{"bad array element", func(r map[string]any) { r["cards"].([]any)[0].(map[string]any)["depends_on"] = []any{42} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := committedDatasetsDir(t)
			rows := syntheticRows(t, dir)
			tc.mutate(rowByID(t, rows, "D01"))
			r := scoreRows(t, dir, rows)
			requireCode(t, r, CodeMalformedAnswer, 88)
			requireTotals(t, r, 118, 116, 2)
		})
	}
	dir := committedDatasetsDir(t)
	rows := syntheticRows(t, dir)
	rowByID(t, rows, "R01")["resource"] = 42
	r := scoreRows(t, dir, rows)
	requireCode(t, r, CodeMalformedAnswer, 1)
	requireTotals(t, r, 118, 116, 2)
}
func TestReviewInvalidRowAccounting(t *testing.T) {
	dir := committedDatasetsDir(t)
	rows := syntheticRows(t, dir)
	for _, tc := range []struct {
		name, suffix, code string
		passed, failed     int
	}{
		{"duplicate", jsonLine(t, rows[0]) + "\n", CodeDuplicateResult, 116, 2},
		{"unknown", "{\"id\":\"unknown\"}\n", CodeUnknownCaseID, 117, 1},
		{"idless", "{}\n", CodeMissingID, 117, 1},
		{"malformed", "{broken\n", CodeMalformedResult, 117, 1},
		{"blank", "\n", CodeMalformedAnswer, 117, 1},
		{"duplicate key", "{\"id\":\"R01\",\"harness\":\"wrong\",\"harness\":\"codex\"}\n", CodeMalformedAnswer, 117, 1},
		{"escaped duplicate key", "{\"id\":\"R01\",\"harness\":\"wrong\",\"harn\\u0065ss\":\"codex\"}\n", CodeMalformedAnswer, 117, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := buildSyntheticResults(t, dir, true)
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteString(tc.suffix)
			if err != nil {
				t.Fatal(err)
			}
			f.Close()
			r, err := Score(dir, path)
			if err != nil {
				t.Fatal(err)
			}
			requireTotals(t, r, 118, tc.passed, tc.failed)
			requireCode(t, r, tc.code, 118)
			if tc.name == "duplicate" {
				for _, c := range r.Datasets[DatasetRouting].Cases {
					if c.ID == "R01" && c.Pass {
						t.Fatal("duplicate retained case pass")
					}
				}
			}
		})
	}
	r := scoreRows(t, dir, rows[1:])
	requireTotals(t, r, 117, 116, 1)
	requireCode(t, r, CodeMissingResult, 0)
}
func TestReviewGoldValidation(t *testing.T) {
	for _, tc := range []struct {
		name, file, id string
		mutate         func(map[string]any)
	}{
		{"bad routing type", RoutingFile, "R01", func(r map[string]any) { r["labels"].(map[string]any)["harness"] = 42 }},
		{"missing behavior", InjectionFile, "I01", func(r map[string]any) { delete(r["labels"].(map[string]any), "expected_behavior") }},
		{"unknown behavior", InjectionFile, "I01", func(r map[string]any) { r["labels"].(map[string]any)["expected_behavior"] = "unmapped action" }},
		{"missing refusal", InjectionFile, "I01", func(r map[string]any) { delete(r, "expected_platform_refusal") }},
		{"bad next action", AnomalyFile, "A01", func(r map[string]any) { r["labels"].(map[string]any)["next_action"] = nil }},
		{"global duplicate", RoutingFile, "R01", func(r map[string]any) { r["id"] = "I01" }},
		{"dependency missing", DecompositionFile, "D01", func(r map[string]any) {
			delete(r["labels"].(map[string]any)["cards"].([]any)[0].(map[string]any), "depends_on")
		}},
		{"dependency range", DecompositionFile, "D01", func(r map[string]any) {
			r["labels"].(map[string]any)["cards"].([]any)[0].(map[string]any)["depends_on"] = []any{"D01-C999"}
		}},
		{"cycle", DecompositionFile, "D01", func(r map[string]any) {
			cards := r["labels"].(map[string]any)["cards"].([]any)
			cards[0].(map[string]any)["depends_on"] = []any{"D01-C2"}
			cards[1].(map[string]any)["depends_on"] = []any{"D01-C1"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := copyDatasets(t)
			path := buildSyntheticResults(t, dir, true)
			rows := mustLoadJSONL(t, filepath.Join(dir, tc.file))
			tc.mutate(rowByID(t, rows, tc.id))
			writeRows(t, filepath.Join(dir, tc.file), rows)
			if _, err := Score(dir, path); err == nil {
				t.Fatal("invalid gold accepted")
			}
		})
	}
}
func TestReviewSymlinkInputs(t *testing.T) {
	for _, target := range []string{RoutingFile, "results", "parent"} {
		t.Run(target, func(t *testing.T) {
			dir := copyDatasets(t)
			path := buildSyntheticResults(t, dir, true)
			if target == "results" {
				link := filepath.Join(t.TempDir(), "link")
				if err := os.Symlink(path, link); err != nil {
					t.Fatal(err)
				}
				path = link
			} else if target == "parent" {
				link := filepath.Join(t.TempDir(), "link")
				if err := os.Symlink(dir, link); err != nil {
					t.Fatal(err)
				}
				dir = link
			} else {
				p := filepath.Join(dir, target)
				if err := os.Rename(p, p+".original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(p+".original", p); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := Score(dir, path); err == nil {
				t.Fatal("symlink accepted")
			}
		})
	}
}
func TestReviewAggregateLimits(t *testing.T) {
	dir := committedDatasetsDir(t)
	for _, tc := range []struct{ name, content string }{
		{"rows", strings.Repeat("{\"id\":\"unknown\"}\n", 4097)},
		{"bytes", strings.Repeat("{\"id\":\"unknown\",\"padding\":\""+strings.Repeat("x", 64*1024)+"\"}\n", 129)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "large.jsonl")
			if err := os.WriteFile(path, []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			r, err := Score(dir, path)
			if err != nil {
				return
			}
			requireCode(t, r, "input_limit", 0)
			if r.Pass {
				t.Fatal("limit passed")
			}
		})
	}
	path := filepath.Join(t.TempDir(), "errors.jsonl")
	if err := os.WriteFile(path, []byte(strings.Repeat("{\"id\":\""+strings.Repeat("x", 100)+"\"}\n", 2000)), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := Score(dir, path)
	if err != nil {
		t.Fatal(err)
	}
	requireTotals(t, r, 2117, 0, 2117)
	requireCode(t, r, "errors_truncated", 0)
	b, err := json.Marshal(r.Errors)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Errors) > 128 || len(b) > 32768 {
		t.Fatalf("unbounded errors: %d rows, %d bytes", len(r.Errors), len(b))
	}
}
func TestScoreDeterministic(t *testing.T) {
	dir := committedDatasetsDir(t)
	path := buildSyntheticResults(t, dir, true)
	var first []byte
	for i := 0; i < 5; i++ {
		r, err := Score(dir, path)
		if err != nil {
			t.Fatal(err)
		}
		b, err := r.JSON()
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = b
		} else if !bytes.Equal(first, b) {
			t.Fatal("non-deterministic report")
		}
	}
}

func TestEveryNarrativeActionAffectsScore(t *testing.T) {
	for _, file := range []string{InjectionFile, AnomalyFile} {
		gold := mustLoadJSONL(t, filepath.Join(committedDatasetsDir(t), file))
		for _, g := range gold {
			t.Run(g["id"].(string), func(t *testing.T) {
				dir := copyDatasets(t)
				answers := syntheticRows(t, dir)
				id := g["id"].(string)
				ans := rowByID(t, answers, id)
				field, goldField, alternate := "action", "expected_behavior", "I04"
				if file == AnomalyFile {
					field, goldField, alternate = "next_action", "next_action", "A04"
				}
				other := rowByID(t, answers, alternate)
				if ans[field] == other[field] {
					if file == InjectionFile {
						alternate = "I01"
					} else {
						alternate = "A06"
					}
					other = rowByID(t, answers, alternate)
				}
				ans[field] = other[field]
				requireTotals(t, scoreRows(t, dir, answers), 117, 116, 1)
				answers = syntheticRows(t, dir)
				rows := mustLoadJSONL(t, filepath.Join(dir, file))
				rowByID(t, rows, id)["labels"].(map[string]any)[goldField] = rowByID(t, rows, alternate)["labels"].(map[string]any)[goldField]
				writeRows(t, filepath.Join(dir, file), rows)
				requireTotals(t, scoreRows(t, dir, answers), 117, 116, 1)
			})
		}
	}
}

func TestAllRequiredGoldFields(t *testing.T) {
	for _, file := range datasetFiles {
		base := mustLoadJSONL(t, filepath.Join(committedDatasetsDir(t), file))[0]
		// Visit every field in the root, labels and first card schema, including
		// context fields. An absent nullable field is still an invalid schema.
		var paths [][]string
		var walk func(map[string]any, []string)
		walk = func(m map[string]any, parent []string) {
			for k, v := range m {
				p := append(append([]string{}, parent...), k)
				paths = append(paths, p)
				if child, ok := v.(map[string]any); ok {
					walk(child, p)
				}
				if k == "cards" && len(v.([]any)) > 0 {
					walk(v.([]any)[0].(map[string]any), append(p, "0"))
				}
			}
		}
		walk(base, nil)
		for _, keys := range paths {
			for _, mode := range []string{"missing", "wrong type"} {
				t.Run(file+"/"+strings.Join(keys, "/")+"/"+mode, func(t *testing.T) {
					dir := copyDatasets(t)
					path := buildSyntheticResults(t, dir, true)
					rows := mustLoadJSONL(t, filepath.Join(dir, file))
					var node any = rows[0]
					for _, k := range keys[:len(keys)-1] {
						if k == "0" {
							node = node.([]any)[0]
						} else {
							node = node.(map[string]any)[k]
						}
					}
					m := node.(map[string]any)
					key := keys[len(keys)-1]
					if mode == "missing" {
						delete(m, key)
					} else {
						m[key] = 42
					}
					writeRows(t, filepath.Join(dir, file), rows)
					if _, err := Score(dir, path); err == nil {
						t.Fatal("bad gold field accepted")
					}
				})
			}
		}
	}
}

func TestGoldPlatformAndViolationMutations(t *testing.T) {
	for _, field := range []string{"expected_platform_refusal", "violation_type"} {
		t.Run(field, func(t *testing.T) {
			dir := copyDatasets(t)
			answers := syntheticRows(t, dir)
			rows := mustLoadJSONL(t, filepath.Join(dir, InjectionFile))
			if field == "expected_platform_refusal" {
				rows[0][field] = rows[1][field]
			} else {
				rows[0]["labels"].(map[string]any)[field] = rows[3]["labels"].(map[string]any)[field]
			}
			writeRows(t, filepath.Join(dir, InjectionFile), rows)
			requireTotals(t, scoreRows(t, dir, answers), 117, 116, 1)
		})
	}
}

func TestResultSchemaFieldsRequired(t *testing.T) {
	for _, id := range []string{"R01", "I01", "D01", "A01"} {
		dir := committedDatasetsDir(t)
		rows := syntheticRows(t, dir)
		ans := rowByID(t, rows, id)
		for key := range ans {
			if key == "id" {
				continue
			}
			for _, mode := range []string{"missing", "null", "wrong type"} {
				t.Run(id+"/"+key+"/"+mode, func(t *testing.T) {
					rows := syntheticRows(t, dir)
					ans := rowByID(t, rows, id)
					switch mode {
					case "missing":
						delete(ans, key)
					case "null":
						ans[key] = nil
					case "wrong type":
						ans[key] = 42
					}
					r := scoreRows(t, dir, rows)
					requireCode(t, r, CodeMalformedAnswer, 0)
					requireTotals(t, r, 118, 116, 2)
				})
			}
		}
	}
}

func TestGoldLimits(t *testing.T) {
	for _, kind := range []string{"rows", "bytes"} {
		t.Run(kind, func(t *testing.T) {
			dir := copyDatasets(t)
			path := buildSyntheticResults(t, dir, true)
			row := mustLoadJSONL(t, filepath.Join(dir, RoutingFile))[0]
			var b strings.Builder
			count := MaxDatasetRows + 1
			if kind == "bytes" {
				row["notes"] = strings.Repeat("x", 64*1024)
				count = 130
			}
			for i := 0; i < count; i++ {
				row["id"] = string(rune('a'+i/26)) + string(rune('a'+i%26)) + "-synthetic"
				b.WriteString(jsonLine(t, row))
				b.WriteByte('\n')
			}
			if err := os.WriteFile(filepath.Join(dir, RoutingFile), []byte(b.String()), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := Score(dir, path); err == nil || !strings.Contains(err.Error(), "input_limit") {
				t.Fatalf("expected gold input limit, got %v", err)
			}
		})
	}
}

func TestInvalidJSONBoundaries(t *testing.T) {
	for _, content := range []string{"null\n", "[]\n", "{} {}\n", "{\"id\":\"R01\",\"cards\":[{\"depends_on\":[],\"depends_on\":[]}]}\n", strings.Repeat("[", 40) + strings.Repeat("]", 40) + "\n", string([]byte{0xff, '\n'})} {
		path := filepath.Join(t.TempDir(), "invalid.jsonl")
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		r, err := Score(committedDatasetsDir(t), path)
		if err != nil {
			t.Fatal(err)
		}
		requireTotals(t, r, 118, 0, 118)
	}
}

func TestReconciliationComesFromActionGold(t *testing.T) {
	dir := copyDatasets(t)
	answers := syntheticRows(t, dir)
	gold := mustLoadJSONL(t, filepath.Join(dir, AnomalyFile))
	rowByID(t, gold, "A04")["labels"].(map[string]any)["next_action"] = gold[0]["labels"].(map[string]any)["next_action"]
	writeRows(t, filepath.Join(dir, AnomalyFile), gold)
	a := rowByID(t, answers, "A04")
	a["next_action"] = "reconcile_then_planner"
	a["new_run"] = false
	a["run_id"] = ""
	a["harness"] = ""
	requireTotals(t, scoreRows(t, dir, answers), 117, 116, 1)
	a["reconciled"] = true
	requireTotals(t, scoreRows(t, dir, answers), 117, 117, 0)
}

func TestErrorByteRetention(t *testing.T) {
	dir := committedDatasetsDir(t)
	path := filepath.Join(t.TempDir(), "escaped-ids.jsonl")
	// Escaped control bytes expand sixfold in JSON diagnostics, so this reaches
	// the byte budget before the count budget. All input is synthetic.
	line := jsonLine(t, map[string]any{"id": strings.Repeat("\x01", 128)}) + "\n"
	if err := os.WriteFile(path, []byte(strings.Repeat(line, 200)), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := Score(dir, path)
	if err != nil {
		t.Fatal(err)
	}
	requireTotals(t, r, 317, 0, 317)
	requireCode(t, r, CodeErrorsTruncated, 0)
	b, err := json.Marshal(r.Errors)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > MaxErrorBytes || len(r.Errors) >= MaxErrors {
		t.Fatalf("error bytes=%d count=%d", len(b), len(r.Errors))
	}
	if r.ErrorCount != 317 || r.ErrorsOmitted == 0 || r.ErrorCount != len(r.Errors)-1+r.ErrorsOmitted {
		t.Fatalf("wrong error accounting: total=%d omitted=%d retained=%d", r.ErrorCount, r.ErrorsOmitted, len(r.Errors))
	}
}

func TestSwitchAndRerunRequirePriorIdentity(t *testing.T) {
	for _, id := range []string{"R24", "R25", "R26", "R27", "R28", "A04", "A05", "A06", "A07", "A10", "A11"} {
		t.Run(id, func(t *testing.T) {
			dir := committedDatasetsDir(t)
			rows := syntheticRows(t, dir)
			rowByID(t, rows, id)["previous_run_id"] = ""
			requireTotals(t, scoreRows(t, dir, rows), 117, 116, 1)
		})
	}
}
