package evalscore

import (
	"os"
	"path/filepath"
	"testing"
)

func TestScoreBadDatasetAndMissingInputs(t *testing.T) {
	for _, kind := range []string{"bad json", "missing labels", "empty", "missing file", "blank row", "duplicate key"} {
		t.Run(kind, func(t *testing.T) {
			dir := copyDatasets(t)
			path := buildSyntheticResults(t, dir, true)
			gold := filepath.Join(dir, RoutingFile)
			switch kind {
			case "missing file":
				gold = filepath.Join(dir, "absent")
				if _, err := Score(dir, gold); err == nil {
					t.Fatal("missing results accepted")
				}
				return
			case "bad json":
				if err := os.WriteFile(gold, []byte("{\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "missing labels":
				if err := os.WriteFile(gold, []byte("{\"id\":\"R01\"}\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "empty":
				if err := os.WriteFile(gold, nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "blank row":
				f, err := os.OpenFile(gold, os.O_APPEND|os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				f.WriteString("\n")
				f.Close()
			case "duplicate key":
				rows := mustLoadJSONL(t, gold)
				line := jsonLine(t, rows[0])
				line = "{\"id\":\"wrong\"," + line[1:] + "\n"
				if err := os.WriteFile(gold, []byte(line), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := Score(dir, path); err == nil {
				t.Fatal("invalid dataset accepted")
			}
		})
	}
}
