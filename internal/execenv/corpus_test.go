package execenv

import (
	"encoding/json"
	"os"
	"testing"
)

type envCorpusCase struct {
	ID     string `json:"id"`
	Bytes  string `json:"bytes"`
	Accept bool   `json:"accept"`
}

// The JSON string encodes byte values as Latin-1 code points, so invalid UTF-8
// can be represented without either JSON decoder repairing the test input.
func corpusMatches(c envCorpusCase, names []string) bool {
	var data []byte
	for _, r := range c.Bytes {
		if r > 255 {
			return false
		}
		data = append(data, byte(r))
	}
	values, err := ParseEnv(data, names)
	if err != nil && (err != ErrEnvironment || values != nil) {
		return false
	}
	return (err == nil) == c.Accept
}

func TestOpsEnvSharedCorpus(t *testing.T) {
	data, err := os.ReadFile("../../tests/profiles/fixtures/ops-env-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus struct {
		Names []string        `json:"names"`
		Cases []envCorpusCase `json:"cases"`
	}
	if json.Unmarshal(data, &corpus) != nil || len(corpus.Cases) < 30 {
		t.Fatal("invalid or incomplete parser corpus")
	}
	seen := map[string]bool{}
	for _, c := range corpus.Cases {
		if c.ID == "" || seen[c.ID] {
			t.Fatal("corpus IDs must be unique")
		}
		seen[c.ID] = true
		t.Run(c.ID, func(t *testing.T) {
			if !corpusMatches(c, corpus.Names) {
				t.Fatal("Go parser disagrees with shared corpus")
			}
			c.Accept = !c.Accept
			if corpusMatches(c, corpus.Names) {
				t.Fatal("corpus comparison missed inverted expectation")
			}
		})
	}
}
