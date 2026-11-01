package main

import "time"

func exhaustChildren(d dependencies, timeout time.Duration) bool {
	deadline := d.now().Add(timeout)
	consecutive := 0
	for d.now().Before(deadline) {
		empty, err := d.wait()
		if !d.now().Before(deadline) {
			return false
		}
		if err != nil && !interruptedWait(err) {
			return false
		}
		if err == nil && empty {
			consecutive++
		} else {
			consecutive = 0
		}
		if consecutive == 2 {
			return true
		}
		// This also bounds repeated EINTR and live-child polling.
		d.sleep(time.Millisecond)
	}
	return false
}
