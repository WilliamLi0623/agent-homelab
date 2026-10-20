package resultcustody

import (
	"strconv"
	"strings"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/runcontract"
)

func TestW2ReceiptIdentityDomain(t *testing.T) {
	request := runcontract.Request{Budget: runcontract.Budget{RuntimeSeconds: 60, FileSizeBytes: 1048576}, ProtocolVersion: 1, RunID: "r1", CardID: "c1", Attempt: 1,
		Host: "example.invalid", WorkerID: 3000, Worktree: "/work/example", Base: strings.Repeat("a", 40),
		ObjectiveFile: "objective.md", ObjectiveSHA256: strings.Repeat("b", 64), Harness: "codex"}
	for _, tc := range []struct {
		name   string
		change func(*runcontract.Request)
		valid  bool
	}{
		{"card64", func(r *runcontract.Request) { r.CardID = strings.Repeat("c", 64) }, true},
		{"card65", func(r *runcontract.Request) { r.CardID = strings.Repeat("c", 65) }, true},
		{"card96", func(r *runcontract.Request) { r.CardID = strings.Repeat("c", 96) }, true},
		{"card97", func(r *runcontract.Request) { r.CardID = strings.Repeat("c", 97) }, false},
		{"card-alphabet", func(r *runcontract.Request) { r.CardID = "A0_z-9" }, true},
		{"card-punctuation", func(r *runcontract.Request) { r.CardID = "c.bad" }, false},
		{"card-leading-dash", func(r *runcontract.Request) { r.CardID = "-bad" }, false},
		{"run64", func(r *runcontract.Request) { r.RunID = strings.Repeat("r", 64) }, true},
		{"run65", func(r *runcontract.Request) { r.RunID = strings.Repeat("r", 65) }, false},
		{"attempt-max", func(r *runcontract.Request) { r.Attempt = 2147483647 }, true},
		{"attempt-zero", func(r *runcontract.Request) { r.Attempt = 0 }, false},
		{"attempt-overflow", func(r *runcontract.Request) { r.Attempt = 2147483648 }, false},
		{"base-sha256", func(r *runcontract.Request) { r.Base = strings.Repeat("a", 64) }, true},
		{"base-short", func(r *runcontract.Request) { r.Base = strings.Repeat("a", 39) }, false},
		{"base-uppercase", func(r *runcontract.Request) { r.Base = strings.Repeat("A", 40) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := request
			tc.change(&req)
			if got := req.Validate() == nil; got != tc.valid {
				t.Fatal("unexpected W1 validation", got)
			}
			r := Seal(Receipt{Key: req.CardID + ":attempt:" + strconv.FormatInt(req.Attempt, 10) + ":collect",
				RequestHash: req.Hash(), CardID: req.CardID, Attempt: req.Attempt, RunID: req.RunID,
				Status: "done", Base: req.Base, Result: req.Base, SHA256: strings.Repeat("c", 64), Size: 1})
			if got := r.Validate() == nil; got != tc.valid {
				t.Fatalf("custody validation = %t, W1 domain requires %t", got, tc.valid)
			}
		})
	}
}

func TestW2ReceiptRejectsInvalidDigestsAndKeys(t *testing.T) {
	for _, field := range []string{"request-hash", "bundle-digest", "base", "result"} {
		for _, value := range []string{strings.Repeat("f", 39), strings.Repeat("g", 64), strings.Repeat("A", 64), strings.Repeat("a", 65)} {
			t.Run(field+"/"+value, func(t *testing.T) {
				r := Receipt{Key: "c1:attempt:1:collect", RequestHash: strings.Repeat("b", 64),
					CardID: "c1", Attempt: 1, RunID: "r1", Status: "done",
					Base: strings.Repeat("a", 40), Result: strings.Repeat("a", 40), SHA256: strings.Repeat("c", 64), Size: 1}
				switch field {
				case "request-hash":
					r.RequestHash = value
				case "bundle-digest":
					r.SHA256 = value
				case "base":
					r.Base = value
				case "result":
					r.Result = value
				}
				if Seal(r).Validate() == nil {
					t.Fatal("invalid digest accepted")
				}
			})
		}
	}
	for _, key := range []string{"c1:attempt:01:collect", "c1:attempt:2:collect", "c2:attempt:1:collect", "c1:attempt:1:start"} {
		r := Seal(Receipt{Key: key, RequestHash: strings.Repeat("b", 64),
			CardID: "c1", Attempt: 1, RunID: "r1", Status: "done",
			Base: strings.Repeat("a", 40), Result: strings.Repeat("a", 40), SHA256: strings.Repeat("c", 64), Size: 1})
		if r.Validate() == nil {
			t.Fatal("noncanonical or foreign key accepted")
		}
	}
}
