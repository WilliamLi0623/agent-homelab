package main

import "testing"

func TestSessionThreadPinMustBeCompleteOrAbsent(t *testing.T) {
	for _, name := range []string{"CODEX_SESSION_THREAD_MODEL_PROVIDER", "CODEX_SESSION_THREAD_MODEL", "CODEX_SESSION_THREAD_EFFORT"} {
		t.Setenv(name, "")
	}
	if _, enabled, err := sessionThreadPinFromEnvironment(); err != nil || enabled {
		t.Fatalf("absent pin = enabled %t, %v; want disabled", enabled, err)
	}
	t.Setenv("CODEX_SESSION_THREAD_MODEL", "model-a")
	if _, _, err := sessionThreadPinFromEnvironment(); err == nil {
		t.Fatal("a partial pin was accepted")
	}
	t.Setenv("CODEX_SESSION_THREAD_MODEL_PROVIDER", "openai")
	t.Setenv("CODEX_SESSION_THREAD_EFFORT", "medium")
	pin, enabled, err := sessionThreadPinFromEnvironment()
	if err != nil || !enabled || pin.ModelProvider != "openai" || pin.Model != "model-a" || pin.Effort != "medium" {
		t.Fatalf("complete pin = %+v, %t, %v", pin, enabled, err)
	}
}
