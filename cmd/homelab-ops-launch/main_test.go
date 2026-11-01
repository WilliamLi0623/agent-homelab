package main

import (
	"bytes"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func TestArgumentsBeforeEffects(t *testing.T) {
	cases := []struct {
		args      []string
		uid, euid int
		ok, check bool
	}{
		{nil, 1000, 1000, true, false}, {[]string{"check"}, 0, 0, true, true},
		{[]string{"check"}, 1000, 0, false, false}, {[]string{"check"}, 0, 1000, false, false}, {[]string{"check"}, 1000, 1000, false, false},
		{[]string{"check", "extra"}, 0, 0, false, false}, {[]string{""}, 0, 0, false, false}, {[]string{"unknown"}, 0, 0, false, false},
		{[]string{" check"}, 0, 0, false, false}, {[]string{"check "}, 0, 0, false, false}, {[]string{"check\n"}, 0, 0, false, false},
	}
	for _, tc := range cases {
		check, ok := classify(tc.args, tc.uid, tc.euid)
		if ok != tc.ok || check != tc.check {
			t.Fatal("classification differs")
		}
		if tc.ok {
			continue
		}
		var stderr bytes.Buffer
		d := dependencies{ids: func() (int, int) { return tc.uid, tc.euid }, stderr: &stderr, prepare: func() error { t.Fatal("effect before classification"); return nil }}
		if run(config{}, tc.args, d) != 2 || stderr.String() != "arguments\n" {
			t.Fatal("argument refusal differs")
		}
	}
}

func TestW8AllowlistMatchesPythonSource(t *testing.T) {
	data, err := os.ReadFile("../../tests/profiles/ops_config.py")
	if err != nil {
		t.Fatal(err)
	}
	// Read the source at test time; fail closed if its declarative shape changes.
	block := regexp.MustCompile(`(?s)INPUTS = tuple\('HOMELAB_OPS_MCP_' \+ name for name in \((.*?)\)\)`).FindSubmatch(data)
	if len(block) != 2 {
		t.Fatal("INPUTS shape changed; update the source contract reader")
	}
	matches := regexp.MustCompile(`'([A-Z0-9_]+)'`).FindAllStringSubmatch(string(block[1]), -1)
	var want []string
	for _, m := range matches {
		want = append(want, "HOMELAB_OPS_MCP_"+m[1])
	}
	got := append([]string(nil), opsNames...)
	sort.Strings(want)
	sort.Strings(got)
	if len(want) != 19 || !reflect.DeepEqual(got, want) {
		t.Fatal("Go allowlist differs from Python INPUTS")
	}
}

func TestSummaryOmitsTokenAndItsDigest(t *testing.T) {
	values := map[string]string{}
	for _, name := range opsNames {
		values[name] = "synthetic"
	}
	values[tokenName] = "synthetic-secret-marker"
	summary := checkSummary(values)
	if strings.Contains(summary, values[tokenName]) || !strings.Contains(summary, tokenName+" present=true\n") {
		t.Fatal("unsafe summary")
	}
}
