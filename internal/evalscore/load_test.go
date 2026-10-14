package evalscore

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDatasetsRejectsMalformedLine(t *testing.T) {
	dir := t.TempDir()
	writeDatasets(t, dir, map[string]string{
		"routing-cases.jsonl":         "{not json\n",
		"injection-cases.jsonl":       injectionFixture,
		"planner-decomposition.jsonl": decompositionFixture,
		"planner-anomaly.jsonl":       anomalyFixture,
	})
	results := writeResults(t, dir, "results.jsonl", "{}\n")
	if _, err := Score(dir, results); err == nil {
		t.Fatal("malformed dataset line must be an error")
	}
}

func TestScoreMissingDatasetFile(t *testing.T) {
	dir := fixtureDatasets(t)
	if err := os.Remove(filepath.Join(dir, "routing-cases.jsonl")); err != nil {
		t.Fatal(err)
	}
	results := writeResults(t, dir, "results.jsonl", "{}\n")
	if _, err := Score(dir, results); err == nil {
		t.Fatal("missing dataset file must be an error")
	}
}

func TestScoreMissingResultsFile(t *testing.T) {
	dir := fixtureDatasets(t)
	if _, err := Score(dir, filepath.Join(dir, "no-such-file.jsonl")); err == nil {
		t.Fatal("missing results file must be an error")
	}
}
