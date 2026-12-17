package opsmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// Only the wire transport is fake: dispatch, per-wire intent persistence,
// journal reload and Proxmox task receipt validation all use production code.
type vm101AdmissionTransport struct {
	t        *testing.T
	lost     string
	ready    bool
	posts    int
	reads    int
	receipts map[string]bool
}

func (tr *vm101AdmissionTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		defer r.Body.Close()
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			tr.t.Fatal(err)
		}
	}
	var data any
	switch r.Method {
	case http.MethodPost:
		kind := "qmsnapshot"
		switch r.URL.Path {
		case "/api2/json/nodes/pve-node/qemu/101/snapshot":
		case "/api2/json/nodes/pve-node/qemu/101/snapshot/ops-safe/rollback",
			"/api2/json/nodes/pve-node/qemu/101/snapshot/ops-other/rollback":
			kind = "qmrollback"
		default:
			tr.t.Fatalf("unexpected mutation path: %s", r.URL.Path)
		}
		tr.posts++
		if tr.lost == "mutation-reply" {
			return nil, io.ErrUnexpectedEOF
		}
		receipt := fmt.Sprintf("UPID:pve-node:001:002:%03d:%s:101:<user>:", tr.posts, kind)
		tr.receipts[receipt] = true
		data = receipt
	case http.MethodGet:
		tr.reads++
		receipt, err := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path,
			"/api2/json/nodes/pve-node/tasks/"), "/status"))
		if err != nil || !tr.receipts[receipt] {
			tr.t.Fatalf("readback did not use an issued task receipt: %s", r.URL.Path)
		}
		if !tr.ready {
			return nil, io.ErrUnexpectedEOF
		}
		parts := strings.Split(receipt, ":")
		pid, _ := strconv.ParseUint(parts[2], 16, 64)
		pstart, _ := strconv.ParseUint(parts[3], 16, 64)
		start, _ := strconv.ParseUint(parts[4], 16, 64)
		data = map[string]any{"upid": receipt, "node": parts[1], "pid": pid, "pstart": pstart,
			"starttime": start, "type": parts[5], "id": parts[6], "user": parts[7], "status": "stopped", "exitstatus": "OK"}
	default:
		tr.t.Fatalf("unexpected method: %s", r.Method)
	}
	body, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		tr.t.Fatal(err)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
		Body: io.NopCloser(strings.NewReader(string(body)))}, nil
}

func vm101AdmissionArgs(t *testing.T, step, card string, attempt int, label string) json.RawMessage {
	t.Helper()
	args := map[string]any{"card_id": card, "idempotency_key": stepKey(card, attempt, step)}
	if step == "snapshot" {
		args["label"] = label
	} else {
		args["snapshot"] = "ops-" + label
		args["confirm"] = true
		args["confirmation"] = "rollback-vm101:" + card
	}
	data, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestVM101UnknownAdmissionAcrossRestart(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"snapshot", "rollback"} {
		for _, lost := range []string{"mutation-reply", "status-reply"} {
			t.Run(step+"/"+lost, func(t *testing.T) {
				cfg := testConfig(t)
				tr := &vm101AdmissionTransport{t: t, lost: lost, receipts: map[string]bool{}}
				call := func(tool string, args json.RawMessage) error {
					// Each call starts a new service and HTTP adapter over the
					// original journal/lock, never a copied or rebuilt journal.
					p := NewProxmoxHTTP(ProxmoxHTTPConfig{BaseURL: "https://pve-node.example.invalid",
						Node: "pve-node", Pool: PoolCodexWorkers, Client: &http.Client{Transport: tr}})
					_, err := NewServer(p, newFakeSSH(), cfg, NullAudit()).CallTool(context.Background(), tool, args)
					return err
				}
				original := vm101AdmissionArgs(t, step, "c1", 1, "safe")
				if err := call(step+"_vm101", original); !errors.Is(err, ErrOutcomeUncertain) || tr.posts != 1 {
					t.Fatalf("lost reply: err=%v submissions=%d", err, tr.posts)
				}
				op := recoveryJournal(t, cfg.StatePath).Operations[stepKey("c1", 1, step)]
				if op == nil || !op.Unknown || op.VMID != 101 || len(op.Wire) != 1 || op.Wire[0].Method != http.MethodPost {
					t.Fatal("lost reply did not retain original VM101 wire intent")
				}
				if (op.Receipt == "") != (lost == "mutation-reply") {
					t.Fatal("unexpected original receipt evidence")
				}
				reads := tr.reads
				preserveAdmissionEvidence(t, cfg, func() error {
					if err := call(step+"_vm101", original); !errors.Is(err, ErrOutcomeUncertain) {
						t.Error("same-key replay admitted", err)
					}
					// Cover both fresh identities for both mutation lanes,
					// including a changed snapshot/label on the same target.
					for _, nextStep := range []string{step, map[string]string{"snapshot": "rollback", "rollback": "snapshot"}[step]} {
						for _, identity := range []struct {
							card    string
							attempt int
						}{{"c1", 2}, {"replacement", 1}} {
							for _, label := range []string{"safe", "other"} {
								err := call(nextStep+"_vm101", vm101AdmissionArgs(t, nextStep, identity.card, identity.attempt, label))
								if !errors.Is(err, ErrOutcomeUncertain) {
									t.Errorf("fresh %s %s %s: %v", nextStep, identity.card, label, err)
								}
								// Log both fresh-key and replacement-card failures on
								// the pre-fix tree instead of stopping after the first.
								t.Logf("%s %s attempt=%d label=%s submissions=%d", nextStep, identity.card, identity.attempt, label, tr.posts)
								if tr.posts != 1 || tr.reads != reads {
									t.Errorf("UNKNOWN escaped before original readback: submissions=%d reads=%d (want 1, %d)", tr.posts, tr.reads, reads)
								}
							}
						}
					}
					return nil
				})

				reconcile := json.RawMessage(fmt.Sprintf(`{"card_id":"c1","idempotency_key":%q}`, stepKey("c1", 1, step)))
				// A failed readback cannot open the gate or rewrite intent.
				preserveAdmissionEvidence(t, cfg, func() error {
					if err := call("reconcile_worker", reconcile); !errors.Is(err, ErrOutcomeUncertain) {
						t.Fatal("unproven original operation settled", err)
					}
					err := call(step+"_vm101", vm101AdmissionArgs(t, step, "replacement", 1, "safe"))
					if !errors.Is(err, ErrOutcomeUncertain) || tr.posts != 1 {
						t.Fatal("failed readback opened admission", err, tr.posts)
					}
					return nil
				})
				if lost == "mutation-reply" {
					if tr.reads != 0 {
						t.Fatal("missing receipt triggered invented readback")
					}
					return // No receipt: keep UNKNOWN; never synthesize one.
				}
				tr.ready = true
				if err := call("reconcile_worker", reconcile); err != nil || tr.posts != 1 || tr.reads != 3 {
					t.Fatal("original receipt reconciliation failed", err, tr.posts, tr.reads)
				}
				op = recoveryJournal(t, cfg.StatePath).Operations[stepKey("c1", 1, step)]
				if op.Unknown || op.Completed == nil {
					t.Fatal("authoritative readback did not durably settle original operation")
				}
				preserveAdmissionEvidence(t, cfg, func() error {
					if err := call(step+"_vm101", original); err != nil || tr.posts != 1 || tr.reads != 3 {
						t.Fatal("completed original replayed instead of returning receipt", err)
					}
					return nil
				})
				if err := call(step+"_vm101", vm101AdmissionArgs(t, step, "c1", 2, "safe")); err != nil || tr.posts != 2 {
					t.Fatal("settled operation blocked fresh attempt", err, tr.posts)
				}
				if err := call(step+"_vm101", vm101AdmissionArgs(t, step, "replacement", 1, "safe")); err != nil || tr.posts != 3 {
					t.Fatal("settled operation blocked replacement card", err, tr.posts)
				}
			})
		}
	}
}
