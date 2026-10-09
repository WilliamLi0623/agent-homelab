package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testDefaultToken = "default-token-value"

func hashOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func writePrincipalsFile(t *testing.T, mode os.FileMode, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "principals.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func loadForTest(t *testing.T, mode os.FileMode, body string) ([]PrincipalCredential, error) {
	t.Helper()
	path := writePrincipalsFile(t, mode, body)
	return LoadPrincipalsFile(path, testDefaultToken, newTestServerNames())
}

func newTestServerNames() []string { return NewServer(nil).ToolNames() }

func TestLoadPrincipalsFileAcceptsValidFile(t *testing.T) {
	body := `[{"name":"hermes","token_sha256":"` + hashOf("hermes-token") + `","tools":["get_task","list_tasks"]},
	{"name":"auditor","token_sha256":"` + strings.ToUpper(hashOf("auditor-token")) + `","tools":["get_task_events"]}]`
	for _, mode := range []os.FileMode{0o600, 0o640, 0o400, 0o440} {
		credentials, err := loadForTest(t, mode, body)
		if err != nil {
			t.Fatalf("mode %o: LoadPrincipalsFile() error = %v", mode, err)
		}
		if len(credentials) != 2 || credentials[0].Principal.Name != "hermes" || credentials[1].Principal.Name != "auditor" {
			t.Fatalf("mode %o: credentials = %+v", mode, credentials)
		}
		if !credentials[0].Principal.Allows("get_task") || credentials[0].Principal.Allows("submit_task") {
			t.Fatalf("hermes allowlist wrong")
		}
		want := sha256.Sum256([]byte("hermes-token"))
		if credentials[0].TokenSHA256 != want {
			t.Fatalf("hermes hash not decoded to raw SHA-256")
		}
	}
}

func TestLoadPrincipalsFileRejectsWideModes(t *testing.T) {
	body := `[{"name":"hermes","token_sha256":"` + hashOf("t") + `","tools":["get_task"]}]`
	for _, mode := range []os.FileMode{0o644, 0o660, 0o604, 0o641, 0o602, 0o777, os.ModeSetgid | 0o640, os.ModeSetuid | 0o640, os.ModeSticky | 0o640} {
		if _, err := loadForTest(t, mode, body); err == nil {
			t.Fatalf("mode %v accepted, want refusal", mode)
		}
	}
}

func TestLoadPrincipalsFileRejectsNonRegularFiles(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadPrincipalsFile(dir, testDefaultToken, newTestServerNames()); err == nil {
		t.Fatal("directory accepted")
	}
	if _, err := LoadPrincipalsFile(filepath.Join(dir, "missing.json"), testDefaultToken, newTestServerNames()); err == nil {
		t.Fatal("missing file accepted")
	}
	// A symlink to a regular file resolves to that file; a symlink to a directory must not pass.
	link := filepath.Join(t.TempDir(), "link.json")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPrincipalsFile(link, testDefaultToken, newTestServerNames()); err == nil {
		t.Fatal("symlink to directory accepted")
	}
}

func TestLoadPrincipalsFileRejectsInvalidContent(t *testing.T) {
	good := hashOf("hermes-token")
	cases := map[string]string{
		"empty file":          ``,
		"not json":            `nope`,
		"object not list":     `{"name":"a"}`,
		"empty list":          `[]`,
		"trailing value":      `[{"name":"a","token_sha256":"` + good + `","tools":["get_task"]}] []`,
		"unknown field":       `[{"name":"a","token_sha256":"` + good + `","tools":["get_task"],"token":"x"}]`,
		"missing name":        `[{"token_sha256":"` + good + `","tools":["get_task"]}]`,
		"blank name":          `[{"name":"  ","token_sha256":"` + good + `","tools":["get_task"]}]`,
		"bad name chars":      `[{"name":"a b\nc","token_sha256":"` + good + `","tools":["get_task"]}]`,
		"reserved name":       `[{"name":"default","token_sha256":"` + good + `","tools":["get_task"]}]`,
		"duplicate names":     `[{"name":"a","token_sha256":"` + good + `","tools":["get_task"]},{"name":"a","token_sha256":"` + hashOf("other") + `","tools":["get_task"]}]`,
		"duplicate hashes":    `[{"name":"a","token_sha256":"` + good + `","tools":["get_task"]},{"name":"b","token_sha256":"` + good + `","tools":["get_task"]}]`,
		"missing hash":        `[{"name":"a","tools":["get_task"]}]`,
		"empty hash":          `[{"name":"a","token_sha256":"","tools":["get_task"]}]`,
		"short hash":          `[{"name":"a","token_sha256":"abcd","tools":["get_task"]}]`,
		"non-hex hash":        `[{"name":"a","token_sha256":"` + strings.Repeat("zz", 32) + `","tools":["get_task"]}]`,
		"long hash":           `[{"name":"a","token_sha256":"` + good + `00","tools":["get_task"]}]`,
		"raw token as hash":   `[{"name":"a","token_sha256":"hermes-token","tools":["get_task"]}]`,
		"default token reuse": `[{"name":"a","token_sha256":"` + hashOf(testDefaultToken) + `","tools":["get_task"]}]`,
		"unknown tool":        `[{"name":"a","token_sha256":"` + good + `","tools":["get_task","drop_database"]}]`,
		"empty tools":         `[{"name":"a","token_sha256":"` + good + `","tools":[]}]`,
		"missing tools":       `[{"name":"a","token_sha256":"` + good + `"}]`,
		"duplicate tool":      `[{"name":"a","token_sha256":"` + good + `","tools":["get_task","get_task"]}]`,
		"wildcard tool":       `[{"name":"a","token_sha256":"` + good + `","tools":["*"]}]`,
	}
	for name, body := range cases {
		if _, err := loadForTest(t, 0o600, body); err == nil {
			t.Errorf("%s: accepted, want refusal", name)
		}
	}
}

func TestLoadPrincipalsFileErrorsNeverEchoSecrets(t *testing.T) {
	secretHash := hashOf(testDefaultToken)
	_, err := loadForTest(t, 0o600, `[{"name":"a","token_sha256":"`+secretHash+`","tools":["get_task"]}]`)
	if err == nil {
		t.Fatal("default token reuse accepted")
	}
	if strings.Contains(err.Error(), secretHash) || strings.Contains(err.Error(), testDefaultToken) {
		t.Fatalf("error leaks secret material: %v", err)
	}
	_, err = loadForTest(t, 0o600, `[{"name":"a","token_sha256":"not-a-hash-secret-value","tools":["get_task"]}]`)
	if err == nil || strings.Contains(err.Error(), "not-a-hash-secret-value") {
		t.Fatalf("malformed hash error = %v, must not echo the value", err)
	}
}

func TestPrincipalAllows(t *testing.T) {
	all := DefaultPrincipal()
	if all.Name != "default" || !all.Allows("dispatch_task") || !all.Allows("anything") {
		t.Fatalf("default principal = %+v, want name default with every tool", all)
	}
	limited := NewPrincipal("hermes", []string{"get_task"})
	if !limited.Allows("get_task") || limited.Allows("submit_task") || limited.Allows("") || limited.Allows("GET_TASK") {
		t.Fatal("limited principal allowlist is not exact")
	}
	var nilPrincipal *Principal
	if nilPrincipal.Allows("get_task") {
		t.Fatal("nil principal must allow nothing")
	}
}

func TestLoadPrincipalsFileRejectsBlankTokenHashes(t *testing.T) {
	blanks := []string{"", " ", "  ", "\t", "\n", "\r\n", " ", " ", "　", "\u0085", " "}
	for _, blank := range blanks {
		body := `[{"name":"hermes","token_sha256":"` + hashOf(blank) + `","tools":["get_task"]}]`
		if _, err := loadForTest(t, 0o600, body); err == nil {
			t.Errorf("hash of %q accepted", blank)
		}
	}
}

func TestLoadPrincipalsFileRefusesBlankDefaultToken(t *testing.T) {
	path := writePrincipalsFile(t, 0o600, `[{"name":"hermes","token_sha256":"`+hashOf("hermes-token")+`","tools":["get_task"]}]`)
	for _, blank := range []string{"", " ", " ", "　\n"} {
		if _, err := LoadPrincipalsFile(path, blank, newTestServerNames()); err == nil {
			t.Errorf("blank default token %q accepted", blank)
		}
	}
}
