package jsonstrict

import "testing"

func TestCheck(t *testing.T) {
	valid := []string{`{}`, `null`, `[]`, `{"a":1,"b":{"a":2}}`, `[{"a":1},{"a":2}]`, `"x"`,
		// Label and annotation keys are case sensitive in Kubernetes.
		`{"metadata":{"labels":{"App":"x","app":"y"},"annotations":{"A":"1","a":"2"}}}`}
	invalid := []string{``, `{"a":1,"a":2}`, `{"a":{"b":1,"b":2}}`, `[{"a":1,"a":2}]`, `{"a":1`, `{"a":1} {}`, `{"a":1}x`, `{`,
		// encoding/json matches struct fields case-insensitively, so keys that
		// differ only by case name one field twice.
		`{"events":{},"EVENTS":[]}`, `{"metadata":{"name":"a","Name":"b"}}`, `{"data":"x","DATA":"y"}`,
		`{"metadata":{"labels":{"a":"1","a":"2"}}}`}
	for _, input := range valid {
		if err := Check([]byte(input)); err != nil {
			t.Errorf("Check(%q) = %v, want nil", input, err)
		}
	}
	for _, input := range invalid {
		if err := Check([]byte(input)); err == nil {
			t.Errorf("Check(%q) = nil, want an error", input)
		}
	}
}
