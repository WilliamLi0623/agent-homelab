// Package workflowcontract parses narrowed, untrusted repository WORKFLOW.md
// contracts and enforces Controller-configured allowlists and toolchain checks.
package workflowcontract

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	MaxContractBytes = 16 << 10
	maxCommandArgs   = 32
	maxCommandArgLen = 256
)

const (
	SourceRequest           = "request"
	SourceWorkflowMD        = "workflow_md"
	SourceControllerDefault = "controller_default"
)

var (
	ErrInvalidContract    = errors.New("workflow contract is invalid")
	ErrDisallowedContract = errors.New("workflow contract rejected by controller allowlist")
	ErrMissingToolchain   = errors.New("requested toolchain is not installed on worker host")
)

var toolchainNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// Contract is the narrow set of hints a repository WORKFLOW.md may declare.
// Untrusted repository content may never specify images, networks, secrets,
// arbitrary host paths, or arbitrary environment variables.
type Contract struct {
	ValidationCommand []string `json:"validation_command,omitempty"`
	Profile           string   `json:"profile,omitempty"`
	Toolchains        []string `json:"toolchains,omitempty"`
}

// RepositoryAllowlist defines what commands, profiles, and toolchain names a
// single repository is permitted to run, plus an optional default command.
type RepositoryAllowlist struct {
	DefaultValidationCommand  []string   `json:"default_validation_command,omitempty"`
	AllowedValidationCommands [][]string `json:"allowed_validation_commands,omitempty"`
	AllowedProfiles           []string   `json:"allowed_profiles,omitempty"`
	AllowedToolchains         []string   `json:"allowed_toolchains,omitempty"`
}

// Allowlist maps normalized repository slugs ("owner/repo") to policies.
type Allowlist struct {
	Repositories map[string]RepositoryAllowlist `json:"repositories"`
}

// Resolved holds the validated command, profile, and metadata selected after
// applying precedence (explicit request -> WORKFLOW.md -> controller default)
// and enforcing both allowlist and host toolchain presence.
type Resolved struct {
	ValidationCommand []string
	ValidationSource  string
	Profile           string
	Toolchains        []string
}

// Parse decodes a narrowed JSON WORKFLOW.md contract from a leading `---`
// frontmatter block, the first ```json fenced block, or raw JSON. Unknown
// fields, trailing tokens, NUL bytes, paths in toolchains, and oversized payloads
// fail closed.
func Parse(raw []byte) (Contract, error) {
	if len(raw) > MaxContractBytes {
		return Contract{}, fmt.Errorf("%w: exceeds %d bytes", ErrInvalidContract, MaxContractBytes)
	}
	if bytes.IndexByte(raw, 0) >= 0 {
		return Contract{}, fmt.Errorf("%w: contains NUL byte", ErrInvalidContract)
	}
	payload, err := extractJSONPayload(string(raw))
	if err != nil {
		return Contract{}, err
	}
	var c Contract
	dec := json.NewDecoder(strings.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Contract{}, fmt.Errorf("%w: %v", ErrInvalidContract, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return Contract{}, fmt.Errorf("%w: trailing JSON tokens are not allowed", ErrInvalidContract)
	}
	if err := validateContract(c); err != nil {
		return Contract{}, err
	}
	return c, nil
}

// ParseAllowlist strictly decodes a Controller-owned workflow allowlist file.
func ParseAllowlist(raw []byte) (Allowlist, error) {
	var a Allowlist
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return Allowlist{}, fmt.Errorf("decode workflow allowlist: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return Allowlist{}, errors.New("decode workflow allowlist: trailing data")
	}
	for repo, policy := range a.Repositories {
		if strings.TrimSpace(repo) == "" {
			return Allowlist{}, errors.New("decode workflow allowlist: empty repository name")
		}
		for _, p := range policy.AllowedProfiles {
			if p != "worker" && p != "worker-strong" {
				return Allowlist{}, fmt.Errorf("decode workflow allowlist: unsupported profile %q", p)
			}
		}
		for _, tc := range policy.AllowedToolchains {
			if !toolchainNamePattern.MatchString(tc) {
				return Allowlist{}, fmt.Errorf("decode workflow allowlist: invalid toolchain name %q", tc)
			}
		}
		if len(policy.DefaultValidationCommand) > 0 {
			if err := validateCommand(policy.DefaultValidationCommand); err != nil {
				return Allowlist{}, fmt.Errorf("decode workflow allowlist: %w", err)
			}
		}
		for _, cmd := range policy.AllowedValidationCommands {
			if err := validateCommand(cmd); err != nil {
				return Allowlist{}, fmt.Errorf("decode workflow allowlist: %w", err)
			}
		}
	}
	return a, nil
}

// Resolve selects ValidationCommand and Profile using 3-tier precedence
// (explicit request -> WORKFLOW.md -> controller default) and checks every
// effective field against allowlist (when provided) and installedToolchains.
func Resolve(repository string, explicitCmd []string, explicitProfile string, contract *Contract, allowlist *Allowlist, installedToolchains []string) (Resolved, error) {
	out := Resolved{Profile: strings.TrimSpace(explicitProfile)}
	if len(explicitCmd) > 0 {
		if err := validateCommand(explicitCmd); err != nil {
			return Resolved{}, err
		}
		out.ValidationCommand = slices.Clone(explicitCmd)
		out.ValidationSource = SourceRequest
	} else if contract != nil && len(contract.ValidationCommand) > 0 {
		out.ValidationCommand = slices.Clone(contract.ValidationCommand)
		out.ValidationSource = SourceWorkflowMD
	}

	if out.Profile == "" && contract != nil && contract.Profile != "" {
		out.Profile = contract.Profile
	}
	if out.Profile != "" && out.Profile != "worker" && out.Profile != "worker-strong" {
		return Resolved{}, fmt.Errorf("%w: unsupported profile %q", ErrInvalidContract, out.Profile)
	}

	if contract != nil && len(contract.Toolchains) > 0 {
		out.Toolchains = slices.Clone(contract.Toolchains)
	}

	if allowlist != nil {
		policy, ok := allowlist.Repositories[repository]
		if !ok {
			return Resolved{}, fmt.Errorf("%w: repository %q is not in allowlist", ErrDisallowedContract, repository)
		}
		if len(out.ValidationCommand) == 0 && len(policy.DefaultValidationCommand) > 0 {
			out.ValidationCommand = slices.Clone(policy.DefaultValidationCommand)
			out.ValidationSource = SourceControllerDefault
		}
		if len(out.ValidationCommand) == 0 {
			return Resolved{}, fmt.Errorf("%w: no validation command from request, WORKFLOW.md, or controller default", ErrInvalidContract)
		}
		if !commandInAllowlist(out.ValidationCommand, policy.AllowedValidationCommands, policy.DefaultValidationCommand) {
			return Resolved{}, fmt.Errorf("%w: validation command is not allowlisted for %q", ErrDisallowedContract, repository)
		}
		if out.Profile != "" && len(policy.AllowedProfiles) > 0 && !slices.Contains(policy.AllowedProfiles, out.Profile) {
			return Resolved{}, fmt.Errorf("%w: profile %q is not allowlisted for %q", ErrDisallowedContract, out.Profile, repository)
		}
		for _, tc := range out.Toolchains {
			if !slices.Contains(policy.AllowedToolchains, tc) {
				return Resolved{}, fmt.Errorf("%w: toolchain %q is not allowlisted for %q", ErrDisallowedContract, tc, repository)
			}
		}
	}

	for _, tc := range out.Toolchains {
		if !slices.Contains(installedToolchains, tc) {
			return Resolved{}, fmt.Errorf("%w: %q", ErrMissingToolchain, tc)
		}
	}

	if len(out.ValidationCommand) == 0 {
		return Resolved{}, fmt.Errorf("%w: validation_command is required", ErrInvalidContract)
	}
	if out.Profile == "" {
		out.Profile = "worker"
	}
	return out, nil
}

// ValidateBaseRef enforces a narrow, safe Git ref / commit-OID syntax before
// any ref is stored or passed to Git CLI invocations.
func ValidateBaseRef(ref string) error {
	if ref == "" || len(ref) > 256 || strings.TrimSpace(ref) != ref {
		return fmt.Errorf("%w: invalid base_ref", ErrInvalidContract)
	}
	if strings.HasPrefix(ref, "-") || strings.HasPrefix(ref, "/") || strings.HasSuffix(ref, "/") {
		return fmt.Errorf("%w: invalid base_ref", ErrInvalidContract)
	}
	for _, bad := range []string{"//", "..", ":", "\\", "~", "^", "?", "*", "[", "@{"} {
		if strings.Contains(ref, bad) {
			return fmt.Errorf("%w: invalid base_ref", ErrInvalidContract)
		}
	}
	for i := 0; i < len(ref); i++ {
		if ref[i] <= 0x20 || ref[i] == 0x7f {
			return fmt.Errorf("%w: invalid base_ref", ErrInvalidContract)
		}
	}
	for _, seg := range strings.Split(ref, "/") {
		if seg == "" || strings.HasPrefix(seg, "-") || strings.HasPrefix(seg, ".") {
			return fmt.Errorf("%w: invalid base_ref", ErrInvalidContract)
		}
	}
	return nil
}

func isHexOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// ReadFromBareRepo reads WORKFLOW.md strictly from a pinned bare Git mirror on
// the Controller host. It validates ref, resolves it to a fixed commit OID
// with `--end-of-options`, and reads `<oid>:WORKFLOW.md` with `--end-of-options`.
// Absent files return (nil, false, nil); oversized files fail closed.
func ReadFromBareRepo(ctx context.Context, gitBinary, repoDir, ref string) ([]byte, bool, error) {
	if strings.TrimSpace(gitBinary) == "" || strings.TrimSpace(repoDir) == "" || strings.TrimSpace(ref) == "" {
		return nil, false, errors.New("git binary, repoDir, and ref are required")
	}
	if err := ValidateBaseRef(ref); err != nil {
		return nil, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	gitEnv := []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"}

	revCmd := exec.CommandContext(ctx, gitBinary, "-C", repoDir, "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	revCmd.Env = gitEnv
	var revOut, revErr bytes.Buffer
	revCmd.Stdout = &limitedWriter{buf: &revOut, max: 128}
	revCmd.Stderr = &limitedWriter{buf: &revErr, max: 2048}
	if err := revCmd.Run(); err != nil {
		return nil, false, fmt.Errorf("resolve pinned WORKFLOW.md ref: %w", err)
	}
	sha := strings.TrimSpace(revOut.String())
	if !isHexOID(sha) {
		return nil, false, fmt.Errorf("%w: resolved base_ref is not a valid commit OID", ErrInvalidContract)
	}

	cmd := exec.CommandContext(ctx, gitBinary, "-C", repoDir, "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "show", "--end-of-options", sha+":WORKFLOW.md")
	cmd.Env = gitEnv
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &limitedWriter{buf: &stdout, max: MaxContractBytes + 1}
	cmd.Stderr = &limitedWriter{buf: &stderr, max: 2048}
	if err := cmd.Run(); err != nil {
		msg := stderr.String()
		if strings.Contains(msg, "does not exist in") || strings.Contains(msg, "exists on disk, but not in") || strings.Contains(msg, "Path 'WORKFLOW.md'") {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("read pinned WORKFLOW.md: %w", err)
	}
	data := stdout.Bytes()
	if len(data) > MaxContractBytes {
		return nil, true, fmt.Errorf("%w: WORKFLOW.md exceeds %d bytes", ErrInvalidContract, MaxContractBytes)
	}
	return data, true, nil
}

type limitedWriter struct {
	buf *bytes.Buffer
	max int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	rem := w.max - w.buf.Len()
	if rem > 0 {
		if len(p) <= rem {
			_, _ = w.buf.Write(p)
		} else {
			_, _ = w.buf.Write(p[:rem])
		}
	}
	return len(p), nil
}

func commandInAllowlist(cmd []string, allowed [][]string, def []string) bool {
	if len(def) > 0 && slices.Equal(cmd, def) {
		return true
	}
	for _, candidate := range allowed {
		if slices.Equal(cmd, candidate) {
			return true
		}
	}
	return false
}

func validateContract(c Contract) error {
	if c.Profile != "" && c.Profile != "worker" && c.Profile != "worker-strong" {
		return fmt.Errorf("%w: unsupported profile %q", ErrInvalidContract, c.Profile)
	}
	if len(c.ValidationCommand) > 0 {
		if err := validateCommand(c.ValidationCommand); err != nil {
			return err
		}
	}
	for _, tc := range c.Toolchains {
		if !toolchainNamePattern.MatchString(tc) {
			return fmt.Errorf("%w: invalid toolchain name %q", ErrInvalidContract, tc)
		}
	}
	return nil
}

func validateCommand(cmd []string) error {
	if len(cmd) == 0 || len(cmd) > maxCommandArgs {
		return fmt.Errorf("%w: invalid validation_command length", ErrInvalidContract)
	}
	for _, arg := range cmd {
		if strings.TrimSpace(arg) == "" || len(arg) > maxCommandArgLen || strings.ContainsAny(arg, "\x00\r\n") {
			return fmt.Errorf("%w: invalid validation_command argument", ErrInvalidContract)
		}
	}
	return nil
}

func extractJSONPayload(text string) (string, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "", fmt.Errorf("%w: empty contract", ErrInvalidContract)
	}
	if strings.HasPrefix(trimmed, "{") {
		return trimmed, nil
	}
	if strings.HasPrefix(trimmed, "---\n") || strings.HasPrefix(trimmed, "---\r\n") {
		lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
		for i := 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				block := strings.TrimSpace(strings.Join(lines[1:i], "\n"))
				if !strings.HasPrefix(block, "{") {
					return "", fmt.Errorf("%w: frontmatter must be a JSON object", ErrInvalidContract)
				}
				return block, nil
			}
		}
	}
	if idx := strings.Index(trimmed, "```json"); idx >= 0 {
		rest := trimmed[idx+len("```json"):]
		if end := strings.Index(rest, "```"); end >= 0 {
			block := strings.TrimSpace(rest[:end])
			if strings.HasPrefix(block, "{") {
				return block, nil
			}
		}
	}
	return "", fmt.Errorf("%w: expected JSON object or frontmatter", ErrInvalidContract)
}
