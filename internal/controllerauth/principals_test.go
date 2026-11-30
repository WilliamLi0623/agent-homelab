package controllerauth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/mcp"
)

func hashOf(token string) string { h := sha256.Sum256([]byte(token)); return hex.EncodeToString(h[:]) }
func validEntry() map[string]any {
	return map[string]any{"name": "reader", "token_sha256": hashOf(strings.Repeat("a", 43)), "scopes": []string{"read"}}
}
func encode(t *testing.T, v any) []byte {
	t.Helper()
	b, e := json.Marshal(v)
	if e != nil {
		t.Fatal(e)
	}
	return b
}
func writeFixture(t *testing.T, data []byte, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "private-principals.json")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}
func TestPrincipalsValidation(t *testing.T) {
	cases := map[string]func(map[string]any){
		"missing name": func(e map[string]any) { delete(e, "name") }, "bad name": func(e map[string]any) { e["name"] = "x\nsecret" }, "long name": func(e map[string]any) { e["name"] = strings.Repeat("x", 65) },
		"missing hash": func(e map[string]any) { delete(e, "token_sha256") }, "short hash": func(e map[string]any) { e["token_sha256"] = "aa" }, "nonhex": func(e map[string]any) { e["token_sha256"] = strings.Repeat("z", 64) },
		"missing scopes": func(e map[string]any) { delete(e, "scopes") }, "empty scopes": func(e map[string]any) { e["scopes"] = []string{} }, "duplicate scopes": func(e map[string]any) { e["scopes"] = []string{"read", "read"} }, "wildcard": func(e map[string]any) { e["scopes"] = []string{"*"} }, "unknown": func(e map[string]any) { e["scopes"] = []string{"task-recovery"} }, "null": func(e map[string]any) { e["name"] = nil }, "unknown field": func(e map[string]any) { e["token"] = "private-value" },
	}
	for name := range reservedNames {
		reserved := name
		cases["reserved-"+name] = func(e map[string]any) { e["name"] = reserved }
	}
	for _, blank := range []string{"", "\n", "\r\n", "\u00a0", "\u2003\u3000"} {
		v := blank
		cases["blankhash-"+hashOf(blank)[:8]] = func(e map[string]any) { e["token_sha256"] = hashOf(v) }
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			e := validEntry()
			mutate(e)
			p := writeFixture(t, encode(t, []any{e}), 0o600)
			_, err := LoadPrincipalsFile(p)
			if err == nil {
				t.Fatal("invalid entry accepted")
			}
			for _, secret := range []string{p, "private-value", hashOf(strings.Repeat("a", 43))} {
				if strings.Contains(err.Error(), secret) {
					t.Fatal("error exposed configuration")
				}
			}
		})
	}
	e := validEntry()
	good := string(encode(t, []any{e}))
	other := validEntry()
	other["name"] = "other"
	for name, data := range map[string]string{"empty": "", "list": "[]", "null": "null", "object": "{}", "trailing": good + " []", "duplicate-key": strings.Replace(good, `"name":"reader"`, `"name":"reader","name":"other"`, 1), "folded-key": strings.Replace(good, `"name"`, `"Name"`, 1), "duplicate-name": string(encode(t, []any{e, e})), "duplicate-hash": string(encode(t, []any{e, other}))} {
		t.Run(name, func(t *testing.T) {
			if _, err := parsePrincipals([]byte(data)); err == nil {
				t.Fatal("invalid JSON accepted")
			}
		})
	}
	for _, mode := range []os.FileMode{0o600, 0o640, 0o400, 0o440} {
		e := validEntry()
		e["token_sha256"] = strings.ToUpper(e["token_sha256"].(string))
		if _, err := LoadPrincipalsFile(writeFixture(t, encode(t, []any{e}), mode)); err != nil {
			t.Fatalf("valid uppercase digest mode %v: %v", mode, err)
		}
	}
}
func TestPrincipalsRejectUnsafeFiles(t *testing.T) {
	data := encode(t, []any{validEntry()})
	for _, mode := range []os.FileMode{0o644, 0o660, 0o604, 0o777, os.ModeSetgid | 0o640, os.ModeSetuid | 0o640, os.ModeSticky | 0o640} {
		if _, err := LoadPrincipalsFile(writeFixture(t, data, mode)); err == nil {
			t.Fatalf("mode %v accepted", mode)
		}
	}
	for _, p := range []string{t.TempDir(), filepath.Join(t.TempDir(), "missing"), writeFixture(t, []byte(strings.Repeat(" ", maxPrincipalsFileBytes+1)), 0o600)} {
		if _, err := LoadPrincipalsFile(p); err == nil {
			t.Fatal("unsafe file accepted")
		}
	}
	target := writeFixture(t, data, 0o600)
	link := filepath.Join(t.TempDir(), "symlink")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPrincipalsFile(link); err == nil {
		t.Fatal("symlink accepted")
	}
}
func TestPrincipalsGatewaySharedValidationParity(t *testing.T) {
	// Controller intentionally tightens duplicate keys, reserved labels and scope
	// vocabulary. These shared fixtures pin the copied security requirements.
	for _, mutate := range []func(map[string]any){func(e map[string]any) {}, func(e map[string]any) { e["name"] = "default" }, func(e map[string]any) { e["name"] = "bad name" }, func(e map[string]any) { e["token_sha256"] = hashOf("") }, func(e map[string]any) { e["token_sha256"] = hashOf("\r\n") }, func(e map[string]any) { e["token_sha256"] = "abc" }, func(e map[string]any) { e["scopes"] = []string{} }, func(e map[string]any) { e["scopes"] = []string{"read", "read"} }} {
		e := validEntry()
		mutate(e)
		cp := writeFixture(t, encode(t, []any{e}), 0o600)
		_, ce := LoadPrincipalsFile(cp)
		e["tools"] = e["scopes"]
		delete(e, "scopes")
		mp := writeFixture(t, encode(t, []any{e}), 0o600)
		_, me := mcp.LoadPrincipalsFile(mp, strings.Repeat("z", 43), []string{"read"})
		if (ce == nil) != (me == nil) {
			t.Fatalf("loader parity: controller=%v gateway=%v", ce, me)
		}
	}
}
func TestRotationAndRevocation(t *testing.T) {
	old, next := strings.Repeat("a", 43), strings.Repeat("b", 43)
	for _, tc := range []struct {
		a     *Authenticator
		oldOK bool
	}{{fixture(t, old, next), true}, {fixture(t, next), false}} {
		for _, token := range []string{old, next} {
			r := httptest.NewRequest("GET", "/", nil)
			r.Header.Set("Authorization", "Bearer "+token)
			want := token == next || tc.oldOK
			if (tc.a.Authenticate(r) != nil) != want {
				t.Fatal("rotation grant mismatch")
			}
		}
	}
	var empty Authenticator
	if empty.Valid() || empty.Authenticate(httptest.NewRequest("GET", "/", nil)) != nil {
		t.Fatal("zero authenticator authorized")
	}
}
