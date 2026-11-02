package main

import "testing"

func TestCompiledRunIdentity(t *testing.T) {
	// S0-R measured stock-image account collisions. Keep the run identity
	// outside the system range and distinct from the ops service's assigned 4991.
	for _, id := range []struct {
		name  string
		value int
	}{
		{"uid", runUID},
		{"gid", runGID},
	} {
		t.Run(id.name, func(t *testing.T) {
			if id.value < 1000 || id.value > 65535 {
				t.Errorf("run %s %d is outside the non-system 16-bit range", id.name, id.value)
			}
			if id.value == 4991 {
				t.Errorf("run %s collides with the ops service identity", id.name)
			}
			// Pin the reviewed allocation, excluding the default first user too.
			if id.value != 4992 {
				t.Errorf("run %s = %d, want 4992", id.name, id.value)
			}
		})
	}
}
