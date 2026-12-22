package main

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
)

func TestDefaultPRTitleRuneBoundary(t *testing.T) {
	const prefix, suffix = "[codex] ", " (task-1)"
	tests := []struct {
		name, objective, want string
	}{
		{"three-byte rune split after one byte", "ab" + strings.Repeat("修", 30), "ab" + strings.Repeat("修", 23)},
		{"three-byte rune split after two bytes", "a" + strings.Repeat("修", 30), "a" + strings.Repeat("修", 23)},
		{"four-byte rune split", "a" + strings.Repeat("𠮷", 30), "a" + strings.Repeat("𠮷", 17)},
		{"three-byte runes already aligned", strings.Repeat("修", 30), strings.Repeat("修", 24)},
		{"ASCII keeps the full budget", strings.Repeat("x", 80), strings.Repeat("x", 72)},
		{"exact budget is not truncated", strings.Repeat("修", 24), strings.Repeat("修", 24)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := defaultPRTitle(domain.Task{ID: "task-1", Objective: tt.objective})
			if !utf8.ValidString(got) {
				t.Errorf("title is not valid UTF-8: %q", got)
			}
			if want := prefix + tt.want + suffix; got != want {
				t.Errorf("title = %q, want %q", got, want)
			}
		})
	}
}
