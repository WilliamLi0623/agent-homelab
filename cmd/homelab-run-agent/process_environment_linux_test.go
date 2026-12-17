package main

import (
	"errors"
	"os"
	"syscall"
	"testing"
)

func TestW3ProcessEnvironmentExitRace(t *testing.T) {
	t.Parallel()
	p := processIdentity{PID: 42, Start: "123"}
	for _, tc := range []struct {
		name         string
		failures     int
		readErr      error
		current      processIdentity
		statErr      error
		state        byte
		wantData     bool
		wantErr      error
		reads, stats int
	}{
		{"no-error", 0, nil, p, nil, 'S', true, nil, 1, 0},
		{"transient-esrch", 1, syscall.ESRCH, p, nil, 'S', true, nil, 2, 1},
		{"two-esrch", 2, syscall.ESRCH, p, nil, 'S', true, nil, 3, 2},
		{"zombie-leader-not-absence", 1, syscall.ESRCH, p, nil, 'Z', true, nil, 2, 1},
		{"persistent-esrch", 10, syscall.ESRCH, p, nil, 'S', false, syscall.ESRCH, 3, 3},
		{"vanished-confirmed", 10, syscall.ESRCH, processIdentity{}, os.ErrNotExist, 0, false, nil, 1, 1},
		{"reused-confirmed", 10, syscall.ESRCH, processIdentity{PID: 42, Start: "124"}, nil, 'S', false, nil, 1, 1},
		{"stat-esrch-not-absence", 10, syscall.ESRCH, processIdentity{}, syscall.ESRCH, 0, false, ErrOutcomeUncertain, 1, 1},
		{"stat-permission-not-absence", 10, syscall.ESRCH, processIdentity{}, os.ErrPermission, 0, false, ErrOutcomeUncertain, 1, 1},
		{"stat-malformed-not-absence", 10, syscall.ESRCH, processIdentity{}, errors.New("invalid stat"), 0, false, ErrOutcomeUncertain, 1, 1},
		{"environ-permission", 10, os.ErrPermission, p, nil, 'S', false, os.ErrPermission, 1, 0},
		{"other-error", 10, syscall.EIO, p, nil, 'S', false, syscall.EIO, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads, stats := 0, 0
			var order string
			// This synthetic environment never comes from the test host.
			const environment = "HOMELAB_RUN_TOKEN=synthetic-exit-race\x00"
			data, err := processEnvironment(p, func(path string) ([]byte, error) {
				if path != "/proc/42/environ" {
					t.Fatalf("unexpected environment path %q", path)
				}
				reads++
				order += "environ;"
				if reads <= tc.failures {
					return nil, &os.PathError{Op: "read", Path: path, Err: tc.readErr}
				}
				return []byte(environment), nil
			}, func(pid int) (processIdentity, int, byte, error) {
				if pid != p.PID {
					t.Fatalf("read back another process: %d", pid)
				}
				stats++
				order += "stat;"
				return tc.current, 42, tc.state, tc.statErr
			})
			if !errors.Is(err, tc.wantErr) || reads != tc.reads || stats != tc.stats {
				t.Fatalf("err=%v reads=%d stats=%d; want err=%v reads=%d stats=%d", err, reads, stats, tc.wantErr, tc.reads, tc.stats)
			}
			if tc.wantData && string(data) != environment || !tc.wantData && len(data) != 0 {
				t.Fatal("environment observation lost or invented evidence")
			}
			wantOrder := ""
			for i := 0; i < tc.reads; i++ {
				wantOrder += "environ;"
				if i < tc.stats {
					wantOrder += "stat;"
				}
			}
			if order != wantOrder {
				t.Fatalf("retry without identity readback: %s", order)
			}
			// The caller tolerates unreadable environments, but must never
			// mistake an unreadable identity readback for that optional evidence.
			if tc.statErr != nil && tc.statErr != os.ErrNotExist && (errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrNotExist)) {
				t.Fatal("incomplete identity evidence could be ignored by the census")
			}
		})
	}
}
