package execenv

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseEnv(t *testing.T) {
	for _, data := range []string{"FIRST=literal==value\nSECOND=two\n", "FIRST=literal==value\nSECOND=two"} {
		got, err := ParseEnv([]byte(data), []string{"FIRST", "SECOND"})
		if err != nil || !reflect.DeepEqual(got, map[string]string{"FIRST": "literal==value", "SECOND": "two"}) {
			t.Fatal("valid literal environment refused")
		}
	}
}

func TestParseEnvRefusalsAreValueFree(t *testing.T) {
	cases := map[string]string{
		"cr": "KEY=marker\r\n", "nul": "KEY=marker\x00\n", "control": "KEY=marker\t\n", "del": "KEY=marker\x7f\n",
		"duplicate": "KEY=marker\nKEY=again\n", "unknown": "UNKNOWN_MARKER=value\n", "missing": "", "quote": "KEY=\"marker\"\n",
		"single_quote": "KEY='marker'\n", "dollar": "KEY=$marker\n", "backquote": "KEY=`marker`\n", "escape": "KEY=mark\\er\n",
		"export": "export KEY=marker\n", "comment": "KEY=marker#comment\n", "comment_line": "#marker\nKEY=value\n",
		"blank": "KEY=marker\n\n", "trailing_space": "KEY=marker \n", "leading_space": "KEY= marker\n", "non_ascii": "KEY=marqué\n",
		"invalid_utf8": "KEY=marker\xff\n", "empty": "KEY=\n", "missing_equals": "KEYmarker\n", "name_space": "KEY =marker\n",
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := ParseEnv([]byte(input), []string{"KEY"})
			if got != nil || err != ErrEnvironment || err.Error() != "environment" {
				t.Fatal("expected fixed environment refusal")
			}
			if strings.Contains(err.Error(), "marker") {
				t.Fatal("input leaked")
			}
		})
	}
}

func TestBuildEnvironment(t *testing.T) {
	t.Setenv("INHERITED_SYNTHETIC", "should-not-escape")
	got, err := BuildEnvironment(map[string]string{"ONE": "one", "TWO": "two"}, []string{"TWO", "ONE"}, []string{"PATH=/usr/bin:/bin", "LANG=C"})
	if err != nil || !reflect.DeepEqual(got, []string{"TWO=two", "ONE=one", "PATH=/usr/bin:/bin", "LANG=C"}) {
		t.Fatal("environment differs")
	}
	for _, fixed := range [][]string{{"ONE=override"}, {"BAD"}, {"X=a\x00b"}, {"PATH=x", "PATH=y"}} {
		if _, err := BuildEnvironment(map[string]string{"ONE": "one"}, []string{"ONE"}, fixed); err != ErrEnvironment {
			t.Fatal("invalid fixed entry accepted")
		}
	}
	if _, err := BuildEnvironment(map[string]string{"ONE": "one", "EXTRA": "leak"}, []string{"ONE"}, nil); err != ErrEnvironment {
		t.Fatal("unexpected entry accepted")
	}
}
