package workerprotocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func protocolSpec() Spec {
	return Spec{Version: Version, TaskID: "task-1", AttemptID: "attempt-1", Repository: "example/repo", RepositoryIdentity: "sha256:" + strings.Repeat("a", 64), RequestedRef: "main", CanonicalRef: "refs/heads/main", BaseCommit: strings.Repeat("b", 40), ObjectFormat: "sha1", Branch: "refs/heads/codex/task-1/attempt-1", ValidationCommand: []string{"go", "test", "./..."}, InitialPromptSHA256: Hash([]byte("initial")), RouteSHA256: strings.Repeat("c", 64)}
}
func TestSpecDigestBindsImmutableInputs(t *testing.T) {
	s := protocolSpec()
	d, err := s.Digest()
	if err != nil || len(d) != 64 {
		t.Fatal("valid spec has no digest", err)
	}
	b, _ := json.Marshal(s)
	sum := sha256.Sum256(b)
	if d != hex.EncodeToString(sum[:]) {
		t.Fatal("digest not canonical")
	}
	cases := []Spec{s, s, s, s, s, s, s, s}
	cases[0].BaseCommit = strings.Repeat("d", 40)
	cases[1].RepositoryIdentity = "sha256:" + strings.Repeat("d", 64)
	cases[2].InitialPromptSHA256 = strings.Repeat("d", 64)
	cases[3].RouteSHA256 = strings.Repeat("d", 64)
	cases[4].RequestedRef = "refs/heads/main"
	cases[5].CanonicalRef = "refs/heads/other"
	cases[6].ValidationCommand = []string{"go test", "./..."}
	cases[7].Repository = "other/repo"
	for _, other := range cases {
		got, e := other.Digest()
		if e != nil || got == d {
			t.Error("different input lost binding", e)
		}
	}
}
func TestSpecRejectsUnsafeOrPartialIdentity(t *testing.T) {
	for _, edit := range []func(*Spec){func(s *Spec) { s.Version = 0 }, func(s *Spec) { s.TaskID = "../x" }, func(s *Spec) { s.BaseCommit = "main" }, func(s *Spec) { s.ObjectFormat = "sha256" }, func(s *Spec) { s.Branch = "refs/heads/foreign" }, func(s *Spec) { s.ValidationCommand = nil }, func(s *Spec) { s.ValidationCommand = []string{"echo", ""} }, func(s *Spec) { s.RouteSHA256 = "" }} {
		s := protocolSpec()
		edit(&s)
		if s.Validate() == nil {
			t.Error("invalid spec accepted")
		}
	}
}
func TestCanonicalDecodeRejectsAmbiguousIdentity(t *testing.T) {
	s := protocolSpec()
	b, _ := json.Marshal(s)
	var got Spec
	if DecodeCanonical(b, &got) != nil {
		t.Fatal("canonical rejected")
	}
	for _, bad := range [][]byte{append(append([]byte{}, b...), []byte(" {}")...), []byte(strings.Replace(string(b), `"task_id":"task-1"`, `"task_id":"other","task_id":"task-1"`, 1)), []byte(strings.Replace(string(b), `"task_id"`, `"TASK_ID"`, 1)), []byte(strings.Replace(string(b), `"task_id"`, `"task\u005fid"`, 1)), []byte(strings.Replace(string(b), `"version":1`, `"version":1,"unknown":true`, 1))} {
		if DecodeCanonical(bad, &got) == nil {
			t.Error("ambiguous/noncanonical envelope accepted")
		}
	}
}
func TestSealedSuccessRequiresCurrentBoundValidationAndObjects(t *testing.T) {
	s := protocolSpec()
	d, _ := s.Digest()
	b := Binding{TaskID: s.TaskID, AttemptID: s.AttemptID, SpecSHA256: d, KeyID: "key-1", JobUID: "job-uid", PodUID: "pod-uid"}
	r := SealedResult{Version: Version, Binding: b, Revision: 1, TurnID: "turn-1", SealID: "seal-1", State: Succeeded, ValidationExitCode: 0, ValidationSHA256: s.ValidationDigest(), Artifact: Artifact{Base: s.BaseCommit, Result: strings.Repeat("d", 40), ObjectFormat: "sha1", Ref: s.Branch, SHA256: strings.Repeat("e", 64), Size: 100}}
	if r.ValidateFor(s, b, 1) != nil {
		t.Fatal("valid sealed result rejected")
	}
	for _, edit := range []func(*SealedResult){func(r *SealedResult) { r.Revision = 2 }, func(r *SealedResult) { r.Binding.PodUID = "other" }, func(r *SealedResult) { r.ValidationExitCode = 1 }, func(r *SealedResult) { r.State = Failed }, func(r *SealedResult) { r.Artifact.Base = strings.Repeat("f", 40) }, func(r *SealedResult) { r.Artifact.Ref = "refs/heads/foreign" }, func(r *SealedResult) { r.Artifact.Size = MaxBundleSize + 1 }, func(r *SealedResult) { r.ValidationSHA256 = "" }} {
		bad := r
		edit(&bad)
		if bad.ValidateFor(s, b, 1) == nil {
			t.Error("foreign/failed sealed result accepted")
		}
	}
}
