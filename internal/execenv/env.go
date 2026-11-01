// Package execenv provides strict file, environment and process primitives.
// Errors are fixed categories: callers must never attach input or syscall text.
package execenv

import (
	"errors"
	"strings"
	"unicode/utf8"
)

var (
	ErrEnvironment = errors.New("environment")
	ErrFile        = errors.New("file")
	ErrPrivilege   = errors.New("privilege")
	ErrExec        = errors.New("exec")
	ErrProcess     = errors.New("process")
)

func validName(name string) bool {
	if name == "" {
		return false
	}
	for i, c := range []byte(name) {
		if c != '_' && (c < 'A' || c > 'Z') && (i == 0 || c < '0' || c > '9') {
			return false
		}
	}
	return true
}

func validValue(value string) bool {
	// FH-4 is silent about empty values and leading space: refuse both.
	if value == "" || strings.TrimSpace(value) != value {
		return false
	}
	for _, c := range []byte(value) {
		if c < 32 || c > 126 || strings.ContainsRune("\"'\\$`#", rune(c)) {
			return false
		}
	}
	return true
}

// ParseEnv accepts one optional final LF, but never an empty line. No shell
// expansion, quoting, escaping, comments, or inherited values are involved.
func ParseEnv(data []byte, names []string) (map[string]string, error) {
	if !utf8.Valid(data) {
		return nil, ErrEnvironment
	}
	allowed := make(map[string]bool, len(names))
	for _, name := range names {
		if !validName(name) || allowed[name] {
			return nil, ErrEnvironment
		}
		allowed[name] = true
	}
	values := make(map[string]string, len(names))
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		name, value, ok := strings.Cut(line, "=")
		if !ok || !allowed[name] || !validValue(value) {
			return nil, ErrEnvironment
		}
		if _, exists := values[name]; exists {
			return nil, ErrEnvironment
		}
		values[name] = value
	}
	if len(values) != len(allowed) {
		return nil, ErrEnvironment
	}
	return values, nil
}

// BuildEnvironment constructs a deterministic, closed envp without consulting
// or changing the process environment. Fixed entries cannot shadow inputs.
func BuildEnvironment(values map[string]string, names, fixed []string) ([]string, error) {
	if len(values) != len(names) {
		return nil, ErrEnvironment
	}
	env := make([]string, 0, len(names)+len(fixed))
	seen := map[string]bool{}
	add := func(name, value string) bool {
		if seen[name] || !validName(name) || !validValue(value) {
			return false
		}
		seen[name] = true
		env = append(env, name+"="+value)
		return true
	}
	for _, name := range names {
		if !add(name, values[name]) {
			return nil, ErrEnvironment
		}
	}
	for _, entry := range fixed {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || !add(name, value) {
			return nil, ErrEnvironment
		}
	}
	return env, nil
}
