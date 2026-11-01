package main

import (
	"errors"
	"io"
	"strconv"
	"strings"
	"time"
)

var errInput = errors.New("input")

// The single reader goroutine only touches memory, never a destination. A
// stalled stdin cannot block refusal; main exits after reporting it. The
// buffered result channel also lets a late producer finish without blocking.
func readFrame(r io.Reader, k kind, timeout time.Duration, d dependencies) ([]byte, error) {
	deadline := d.now().Add(timeout)
	tick, stop := d.timer(timeout)
	defer stop()
	type result struct {
		data []byte
		err  error
	}
	done := make(chan result, 1)
	go func() { b, e := parseFrame(r, k); done <- result{b, e} }()
	select {
	case <-tick:
		return nil, errInput
	case v := <-done:
		if !d.now().Before(deadline) {
			return nil, errInput
		}
		return v.data, v.err
	}
}
func parseFrame(r io.Reader, k kind) ([]byte, error) {
	header := make([]byte, 0, 64)
	var one [1]byte
	for {
		if len(header) == 64 {
			return nil, errInput
		}
		if _, err := io.ReadFull(r, one[:]); err != nil {
			return nil, errInput
		}
		header = append(header, one[0])
		if one[0] == '\n' {
			break
		}
		if one[0] < 32 || one[0] > 126 {
			return nil, errInput
		}
	}
	parts := strings.Split(string(header[:len(header)-1]), " ")
	if len(parts) != 3 || parts[0] != "HWT1" || parts[1] != k.name {
		return nil, errInput
	}
	if _, ok := lookupKind(parts[1]); !ok {
		return nil, errInput
	}
	s := parts[2]
	if s == "" || (len(s) > 1 && s[0] == '0') {
		return nil, errInput
	}
	for _, c := range []byte(s) {
		if c < '0' || c > '9' {
			return nil, errInput
		}
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil || n > uint64(k.bound) || (k.control && n != 0) {
		return nil, errInput
	}
	data := make([]byte, int(n))
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, errInput
	}
	// An EOF is required, including when n==0. A partial frame or a live
	// producer that has not closed its stream is never completion evidence.
	if n, err := r.Read(one[:]); n != 0 || err != io.EOF {
		return nil, errInput
	}
	return data, nil
}
