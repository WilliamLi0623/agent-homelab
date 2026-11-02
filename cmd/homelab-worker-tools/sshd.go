package main

import (
	"fmt"
	"strconv"
	"strings"
)

const serviceProperties = "LoadState,UnitFileState,ActiveState,SubState,Result,Job,MainPID"
const socketProperties = "LoadState,ActiveState,Job"

// Closed, bounded KEY=VALUE parser. Neither keys nor values reach diagnostics.
func unitFields(data []byte, properties string) (map[string]string, bool) {
	if len(data) == 0 || len(data) > 4096 || data[len(data)-1] != '\n' {
		return nil, false
	}
	allowed := map[string]bool{}
	for _, k := range strings.Split(properties, ",") {
		allowed[k] = true
	}
	fields := map[string]string{}
	for _, line := range strings.Split(string(data[:len(data)-1]), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok || !allowed[k] {
			return nil, false
		}
		if _, duplicate := fields[k]; duplicate {
			return nil, false
		}
		for _, c := range []byte(v) {
			if c < 32 || c > 126 {
				return nil, false
			}
		}
		fields[k] = v
	}
	return fields, len(fields) == len(allowed)
}
func sshdActivate(cfg config, d dependencies, op string) (string, int) {
	invoke := func(args ...string) ([]byte, error) {
		return child(cfg, d, childCommand{path: cfg.systemctlPath, args: append([]string{"--no-pager", "--no-ask-password"}, args...), env: []string{"PATH=/usr/bin:/bin", "LANG=C"}, bound: 4096})
	}
	if op == "install" {
		for _, action := range []string{"unmask", "enable", "start"} {
			if _, err := invoke(action, "ssh.service"); err != nil {
				return childFailure(err)
			}
		}
	}
	service, err := invoke("show", "ssh.service", "--property="+serviceProperties)
	if err != nil {
		return childFailure(err)
	}
	s, ok := unitFields(service, serviceProperties)
	if !ok || s["LoadState"] != "loaded" || s["UnitFileState"] != "enabled" || s["ActiveState"] != "active" || s["SubState"] != "running" || s["Result"] != "success" || s["Job"] != "" {
		return "refused predicate", 1
	}
	pid, err := strconv.ParseUint(s["MainPID"], 10, 32)
	if err != nil || pid == 0 || strconv.FormatUint(pid, 10) != s["MainPID"] {
		return "refused predicate", 1
	}
	socket, err := invoke("show", "ssh.socket", "--property="+socketProperties)
	if err != nil {
		return childFailure(err)
	}
	sock, ok := unitFields(socket, socketProperties)
	if !ok || sock["LoadState"] != "masked" || sock["ActiveState"] != "inactive" || sock["Job"] != "" {
		return "refused predicate", 1
	}
	// Rule D assigns listener-to-policy binding to E4/I7. No in-guest
	// listener command/protocol is specified; do not invent or assert evidence.
	// Every string here is a constant established by the predicates. File
	// metadata is intentionally absent; MainPID is the only numeric unit value.
	return fmt.Sprintf("ok service_load=loaded service_file=enabled service_active=active service_sub=running service_result=success service_job=false service_main_pid=%d socket_load=masked socket_active=inactive socket_job=false", pid), 0
}
