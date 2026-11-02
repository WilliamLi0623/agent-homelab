package main

import "testing"

func TestCompiledServiceIdentity(t *testing.T) {
	// S0-R measured stock-image account collisions. Keep the service identity
	// outside the system range and distinct from the worker's assigned 4992.
	for _, id := range []struct {
		name  string
		value int
	}{
		{"uid", serviceUID},
		{"gid", serviceGID},
	} {
		t.Run(id.name, func(t *testing.T) {
			if id.value < 1000 || id.value > 65535 {
				t.Errorf("service %s %d is outside the non-system 16-bit range", id.name, id.value)
			}
			if id.value == 4992 {
				t.Errorf("service %s collides with the worker run identity", id.name)
			}
			// Pin the reviewed allocation, excluding the default first user too.
			if id.value != 4991 {
				t.Errorf("service %s = %d, want 4991", id.name, id.value)
			}
		})
	}
}
