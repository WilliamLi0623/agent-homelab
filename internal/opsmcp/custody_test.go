package opsmcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/WilliamLi0623/agent-homelab/internal/resultcustody"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestW2MetadataCannotRelease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := testConfig(t)
	f := newFakeSSH()
	s := NewServer(newFakeProxmox(), f, cfg, NullAudit())
	req := attemptRequest("c1", 1, "worker-1")
	rec := attemptStart(t, s, req)
	rec.Status = RunStatusDone
	f.runs[rec.RunID] = rec
	if _, err := s.CollectRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect"); err == nil {
		t.Error("metadata-only collect succeeded")
	}
	if recoveryJournal(t, cfg.StatePath).Operations[req.IdempotencyKey].Released {
		t.Fatal("terminal metadata released reservation")
	}
}

func TestW2DestroyWithoutRunCustodyRefuses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := testConfig(t)
	p := newFakeProxmox()
	s := NewServer(p, newFakeSSH(), cfg, NullAudit())
	w, err := s.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.DestroyWorker(ctx, DestroyWorkerParams{w.VMID, "c1", "c1:attempt:1:destroy"}); err == nil {
		t.Error("destroy without custody succeeded")
	}
	if len(p.destroyCalls) != 0 {
		t.Fatal("destroy submitted without custody")
	}
}

// Synthetic source and independent storage are separate temporary directories.
// Git creates real objects; no source checkout is available to storage verification.
type custodySource struct {
	path      string
	receipt   CustodyReceipt
	opens     int
	interrupt bool
}

func (s *custodySource) Describe(context.Context, StartRunRequest, RunRecord) (CustodyReceipt, error) {
	return s.receipt, nil
}
func (s *custodySource) Open(context.Context, CustodyReceipt) (io.ReadCloser, error) {
	s.opens++
	b, err := os.ReadFile(s.path)
	if err != nil {
		return nil, err
	}
	if s.interrupt {
		return &brokenTransfer{data: b[:len(b)/2]}, nil
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

type brokenTransfer struct{ data []byte }

func (b *brokenTransfer) Read(p []byte) (int, error) {
	if len(b.data) == 0 {
		return 0, io.ErrUnexpectedEOF
	}
	n := copy(p, b.data)
	b.data = b.data[n:]
	return n, nil
}
func (*brokenTransfer) Close() error { return nil }

type countedCustody struct {
	resultcustody.Storage
	puts     int
	losePut  bool
	loseRead bool
}

func (s *countedCustody) Put(ctx context.Context, r CustodyReceipt, src io.Reader) error {
	s.puts++
	err := s.Storage.Put(ctx, r, src)
	if err == nil && s.losePut {
		return io.EOF
	}
	return err
}
func (s *countedCustody) Read(ctx context.Context, key string) (CustodyReceipt, error) {
	r, err := s.Storage.Read(ctx, key)
	if err == nil && s.loseRead {
		return CustodyReceipt{}, io.EOF
	}
	return r, err
}
func custodyGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_AUTHOR_NAME=Fixture", "GIT_COMMITTER_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@users.noreply.github.com", "GIT_COMMITTER_EMAIL=fixture@users.noreply.github.com"}
	b, err := cmd.Output()
	if err != nil {
		t.Fatalf("fixture Git %v: %v", args, err)
	}
	return strings.TrimSpace(string(b))
}
func custodyFixture(t *testing.T) (*Server, *FakeCustodyTransport, *fakeProxmox, Config, *custodySource, *countedCustody, string, StartRunRequest, RunRecord) {
	t.Helper()
	return custodyIdentityFixture(t, "c1", "sha1")
}

func custodyIdentityFixture(t *testing.T, card, format string) (*Server, *FakeCustodyTransport, *fakeProxmox, Config, *custodySource, *countedCustody, string, StartRunRequest, RunRecord) {
	t.Helper()
	ctx := context.Background()
	cfg := testConfig(t)
	p := newFakeProxmox()
	runs := newFakeSSH()
	source := t.TempDir()
	storageRoot := t.TempDir()
	custodyGit(t, source, "init", "--quiet", "--template=", "--object-format="+format, "-b", "result")
	os.WriteFile(filepath.Join(source, "content"), []byte("synthetic base"), 0600)
	custodyGit(t, source, "add", "content")
	custodyGit(t, source, "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "base")
	base := custodyGit(t, source, "rev-parse", "HEAD")
	os.WriteFile(filepath.Join(source, "content"), []byte("synthetic result"), 0600)
	custodyGit(t, source, "add", "content")
	custodyGit(t, source, "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "result")
	result := custodyGit(t, source, "rev-parse", "HEAD")
	path := filepath.Join(source, "export.bundle")
	custodyGit(t, source, "bundle", "create", path, "refs/heads/result")
	bytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(bytes)
	req := attemptRequest(card, 1, "worker-1")
	req.BaseRef = base
	req.Repo = source
	rec := RunRecord{ResultCommit: result, RunID: runIdentity(req), Status: RunStatusDone, CardID: req.CardID, Host: req.Host, Harness: req.Harness}
	r := resultcustody.Seal(CustodyReceipt{Key: stepKey(card, 1, "collect"), RequestHash: nativeRequest(req).Hash(), CardID: req.CardID, Attempt: 1, RunID: rec.RunID, Status: "done", Base: base, Result: result, SHA256: hex.EncodeToString(digest[:]), Size: int64(len(bytes))})
	src := &custodySource{path: path, receipt: r}
	fs, err := resultcustody.NewFilesystem(storageRoot)
	if err != nil {
		t.Fatal(err)
	}
	storage := &countedCustody{Storage: fs}
	transport := &FakeCustodyTransport{SSHExecutor: runs, Source: src, Storage: storage}
	s := NewServer(p, transport, cfg, NullAudit())
	if _, err := s.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: card, IdempotencyKey: stepKey(card, 1, "create")}); err != nil {
		t.Fatal(err)
	}
	attemptStart(t, s, req)
	runs.runs[rec.RunID] = rec
	return s, transport, p, cfg, src, storage, storageRoot, req, rec
}
func heldCustody(t *testing.T, s *Server, p *fakeProxmox, cfg Config, req StartRunRequest) {
	t.Helper()
	ctx := context.Background()
	if recoveryJournal(t, cfg.StatePath).Operations[req.IdempotencyKey].Released {
		t.Fatal("unverified result released run")
	}
	if err := s.DestroyWorker(ctx, DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"}); err == nil || len(p.destroyCalls) != 0 {
		t.Fatal("unverified result reached destroy", err)
	}
	if _, err := s.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "c2", IdempotencyKey: "c2:attempt:1:create"}); err == nil {
		t.Fatal("new card escaped custody hold")
	}
}
func TestW2LostCustodyRepliesReconcileOnce(t *testing.T) {
	t.Parallel()
	for _, loss := range []string{"transfer-reply", "receipt-read", "journal-receipt"} {
		t.Run(loss, func(t *testing.T) {
			ctx := context.Background()
			s, f, p, cfg, src, storage, root, req, rec := custodyFixture(t)
			storage.losePut = loss == "transfer-reply"
			storage.loseRead = loss == "receipt-read"
			if loss == "journal-receipt" {
				f.Storage = &journalLossStorage{Storage: storage, s: s, path: cfg.StatePath}
			}
			if _, err := s.TransferRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect"); err == nil {
				t.Fatal("lost reply reported success")
			}
			s = NewServer(p, f, cfg, NullAudit())
			heldCustody(t, s, p, cfg, req)
			if _, err := s.TransferRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect"); err == nil {
				t.Fatal("UNKNOWN replay succeeded")
			}
			if storage.puts != 1 || src.opens != 1 {
				t.Fatal("transfer repeated")
			}
			storage.loseRead = false
			storage.losePut = false
			fs, err := resultcustody.NewFilesystem(root)
			if err != nil {
				t.Fatal(err)
			}
			// Restart the collector and delete the source/worker only in this fixture.
			if err := os.RemoveAll(filepath.Dir(src.path)); err != nil {
				t.Fatal(err)
			}
			delete(f.SSHExecutor.(*fakeSSH).runs, rec.RunID)
			f = &FakeCustodyTransport{SSHExecutor: f.SSHExecutor, Source: src, Storage: fs}
			s = NewServer(p, f, cfg, NullAudit())
			if _, err := s.reconcile(ctx, "c1", "c1:attempt:1:collect"); err != nil {
				t.Fatal("custody-only readback failed", err)
			}
			if err := s.DestroyWorker(ctx, DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"}); err != nil {
				t.Fatal(err)
			}
			if len(p.destroyCalls) != 1 || storage.puts != 1 {
				t.Fatal("wrong effect count")
			}
		})
	}
}

type journalLossStorage struct {
	resultcustody.Storage
	s    *Server
	path string
}

func (f *journalLossStorage) Put(ctx context.Context, r CustodyReceipt, src io.Reader) error {
	err := f.Storage.Put(ctx, r, src)
	if err == nil {
		f.s.config.StatePath = f.path + "/missing"
	}
	return err
}
func TestW2InterruptedTransferRetainsReservation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, p, cfg, src, storage, _, req, rec := custodyFixture(t)
	src.interrupt = true
	if _, err := s.TransferRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect"); err == nil {
		t.Fatal("partial transfer accepted")
	}
	src.interrupt = false
	s = NewServer(p, f, cfg, NullAudit())
	for i := 0; i < 2; i++ {
		if _, err := s.reconcile(ctx, "c1", "c1:attempt:1:collect"); err == nil {
			t.Fatal("partial transfer reconciled")
		}
		if _, err := s.TransferRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect"); err == nil {
			t.Fatal("partial transfer replayed")
		}
	}
	heldCustody(t, s, p, cfg, req)
	if storage.puts != 1 || src.opens != 1 {
		t.Fatal("restart duplicated transfer")
	}
}
func TestW2InvalidBundleCannotRelease(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"corrupt", "truncated", "unimportable", "missing-base", "wrong-result", "wrong-binding", "missing-bytes"} {
		t.Run(variant, func(t *testing.T) {
			ctx := context.Background()
			s, f, p, cfg, src, storage, _, req, rec := custodyFixture(t)
			b, err := os.ReadFile(src.path)
			if err != nil {
				t.Fatal(err)
			}
			switch variant {
			case "corrupt":
				b[len(b)-1] ^= 1
			case "truncated":
				b = b[:len(b)/2]
			case "unimportable":
				b = []byte("not a Git bundle")
			case "missing-base":
				custodyGit(t, req.Repo, "bundle", "create", src.path, "refs/heads/result", "^"+req.BaseRef)
				b, _ = os.ReadFile(src.path)
			case "wrong-result":
				src.receipt.Result = strings.Repeat("f", 40)
			case "wrong-binding":
				src.receipt.Attempt = 2
				src.receipt.Key = "c1:attempt:2:collect"
			case "missing-bytes":
				os.Remove(src.path)
			}
			if variant != "missing-bytes" {
				if err := os.WriteFile(src.path, b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			// For these cases even an accurate digest/size cannot prove importability.
			if variant == "unimportable" || variant == "missing-base" {
				h := sha256.Sum256(b)
				src.receipt.SHA256 = hex.EncodeToString(h[:])
				src.receipt.Size = int64(len(b))
			}
			src.receipt = resultcustody.Seal(src.receipt)
			if _, err := s.TransferRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect"); err == nil {
				t.Fatal("invalid bundle accepted")
			}
			s = NewServer(p, f, cfg, NullAudit())
			heldCustody(t, s, p, cfg, req)
			if _, err := s.reconcile(ctx, "c1", "c1:attempt:1:collect"); err == nil {
				t.Fatal("invalid bytes reconciled")
			}
			if storage.puts > 1 || src.opens > 1 {
				t.Fatal("invalid transfer replayed")
			}
		})
	}
}
func TestW2RevalidatesBytesBeforeDestroy(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"corrupt", "truncate", "remove", "receipt"} {
		t.Run(variant, func(t *testing.T) {
			ctx := context.Background()
			s, f, p, cfg, src, storage, root, _, rec := custodyFixture(t)
			if _, err := s.TransferRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect"); err != nil {
				t.Fatal(err)
			}
			paths, err := filepath.Glob(filepath.Join(root, "*", "result.bundle"))
			if err != nil || len(paths) != 1 {
				t.Fatal(paths, err)
			}
			switch variant {
			case "corrupt":
				b, _ := os.ReadFile(paths[0])
				b[len(b)-1] ^= 1
				os.WriteFile(paths[0], b, 0600)
			case "truncate":
				os.Truncate(paths[0], 4)
			case "remove":
				os.Remove(paths[0])
			case "receipt":
				os.WriteFile(filepath.Join(filepath.Dir(paths[0]), "receipt.json"), []byte("{}"), 0600)
			}
			s = NewServer(p, f, cfg, NullAudit())
			if err := s.DestroyWorker(ctx, DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"}); err == nil || len(p.destroyCalls) != 0 {
				t.Fatal("changed custody destroyed worker")
			}
			if _, err := s.TransferRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect"); err == nil {
				t.Fatal("changed custody returned collected")
			}
			if _, err := s.CollectRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect"); err == nil {
				t.Fatal("public collect accepted corrupt custody")
			}
			if storage.puts != 1 || src.opens != 1 {
				t.Fatal("corruption replayed transfer")
			}
		})
	}
}

func TestW2DestroyKeepsOriginalUPID(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"delayed-task", "lost-reply", "foreign-receipt", "missing-custody"} {
		t.Run(variant, func(t *testing.T) {
			ctx := context.Background()
			cfg := testConfig(t)
			platform := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
			s := lxcServer(t, platform, cfg)
			f := &attemptSSH{fakeSSH: newFakeSSH(), custody: map[string]bool{}}
			s.ssh = f
			if _, err := s.CreateWorker(ctx, lxcRequest()); err != nil {
				t.Fatal(err)
			}
			req := attemptRequest("c1", 1, "worker-1")
			rec := attemptStart(t, s, req)
			rec.Status = RunStatusDone
			f.runs[rec.RunID], f.custody[rec.RunID] = rec, true
			switch variant {
			case "delayed-task":
				platform.taskPhase = "vzdestroy"
				platform.taskStatus = "running"
				platform.taskExit = ""
			case "lost-reply":
				platform.lose = "destroy"
			case "foreign-receipt":
				platform.receipts = map[string]string{"destroy": "UPID:pve-node:001:002:005:vzdestroy:3001:<user>:"}
			case "missing-custody":
				f.custody[rec.RunID] = false
			}
			if err := s.DestroyWorker(ctx, DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"}); err == nil {
				t.Fatal("unproven destroy succeeded")
			}
			j := recoveryJournal(t, cfg.StatePath)
			o := j.Operations["c1:attempt:1:destroy"]
			if variant == "missing-custody" {
				if o != nil || len(platform.writes) != 3 {
					t.Fatal("missing custody reached DELETE")
				}
				return
			}
			if o == nil || !o.Unknown || j.Operations["c1:attempt:1:create"].Released {
				t.Fatal("destroy lost reservation")
			}
			want := "UPID:pve-node:001:002:005:vzdestroy:3000:<user>:"
			if variant == "lost-reply" {
				want = ""
			}
			if variant == "foreign-receipt" {
				want = platform.receipts["destroy"]
			}
			if o.Receipt != want {
				t.Fatal("original UPID not preserved")
			}
			platform.taskStatus = "stopped"
			platform.taskExit = "OK"
			platform.lose = ""
			s = NewServer(s.proxmox, f, cfg, NullAudit())
			_, err := s.reconcile(ctx, "c1", "c1:attempt:1:destroy")
			if variant == "delayed-task" {
				if err != nil {
					t.Fatal("original receipt could not settle", err)
				}
			} else if err == nil {
				t.Fatal("absence settled without original exact UPID")
			}
			s.DestroyWorker(ctx, DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"})
			if len(platform.writes) != 4 {
				t.Fatal("DELETE replayed")
			}
			if recoveryJournal(t, cfg.StatePath).Operations["c1:attempt:1:destroy"].Receipt != want {
				t.Fatal("readback replaced original receipt")
			}
		})
	}
}

func TestW2ConcurrentCollectorsTransferOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, p, cfg, src, storage, _, _, rec := custodyFixture(t)
	errors := make(chan error, 2)
	for _, server := range []*Server{s, NewServer(p, f, cfg, NullAudit())} {
		go func(server *Server) {
			_, err := server.TransferRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect")
			errors <- err
		}(server)
	}
	for i := 0; i < 2; i++ {
		if err := <-errors; err != nil {
			t.Fatal(err)
		}
	}
	if storage.puts != 1 || src.opens != 1 {
		t.Fatal("concurrent collectors duplicated transfer")
	}
	if _, err := s.CollectRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect"); err != nil {
		t.Fatal("public custody read failed", err)
	}
}
func TestW2BoundedStorageRejectsOversizeAndChangedKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, p, cfg, src, storage, _, req, rec := custodyFixture(t)
	src.receipt.Size = resultcustody.MaxBundleSize + 1
	src.receipt = resultcustody.Seal(src.receipt)
	if _, err := s.TransferRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect"); err == nil {
		t.Fatal("oversized export accepted")
	}
	heldCustody(t, s, p, cfg, req)
	if storage.puts != 0 || src.opens != 0 {
		t.Fatal("oversized export opened transport")
	}
	if _, err := s.TransferRun(ctx, rec.RunID, "c1", "c1:attempt:2:collect"); err == nil {
		t.Fatal("new key escaped reservation")
	}
}

// Exit inside the actual filesystem writer after a partial write, bypassing
// Close/defer. The parent collector must keep UNKNOWN across its own restart.
func TestW2CollectorProcessCrash(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, p, cfg, src, storage, root, req, rec := custodyFixture(t)
	f.Storage = &crashCustody{Storage: storage, root: root}
	if _, err := s.TransferRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect"); err == nil {
		t.Fatal("crashed collector reported success")
	}
	partial, err := filepath.Glob(filepath.Join(root, "*", "result.bundle"))
	if err != nil || len(partial) != 1 {
		t.Fatal("no partial durable transfer", err)
	}
	if info, err := os.Stat(partial[0]); err != nil || info.Size() != 1 {
		t.Fatal("crash was not mid-transfer", err)
	}
	f.Storage = storage
	s = NewServer(p, f, cfg, NullAudit())
	if _, err := s.reconcile(ctx, "c1", "c1:attempt:1:collect"); err == nil {
		t.Fatal("partial transfer settled")
	}
	if _, err := s.TransferRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect"); err == nil {
		t.Fatal("crash replayed transfer")
	}
	heldCustody(t, s, p, cfg, req)
	if src.opens != 1 {
		t.Fatal("crashed source reopened")
	}
}

type crashCustody struct {
	resultcustody.Storage
	root string
}

func (f *crashCustody) Put(ctx context.Context, r CustodyReceipt, src io.Reader) error {
	data, _ := json.Marshal(r)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestW2CollectorCrashHelper$")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "W2_CRASH_ROOT=" + f.root, "W2_CRASH_RECEIPT=" + string(data)}
	cmd.Stdin = src
	return cmd.Run()
}
func TestW2CollectorCrashHelper(t *testing.T) {
	t.Parallel()
	root := os.Getenv("W2_CRASH_ROOT")
	if root == "" {
		return
	}
	var r CustodyReceipt
	if json.Unmarshal([]byte(os.Getenv("W2_CRASH_RECEIPT")), &r) != nil {
		os.Exit(24)
	}
	storage, err := resultcustody.NewFilesystem(root)
	if err != nil {
		os.Exit(25)
	}
	storage.Put(context.Background(), r, &crashReader{})
	os.Exit(26)
}

type crashReader struct{ read bool }

func (r *crashReader) Read(b []byte) (int, error) {
	if r.read {
		os.Exit(23)
	}
	r.read = true
	return os.Stdin.Read(b[:1])
}
