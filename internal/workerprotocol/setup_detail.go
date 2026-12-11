package workerprotocol

import (
	"strconv"
	"strings"
)

// A setup failure detail is "<stage>/<class>" from a fixed vocabulary, or
// "<stage>/git_exit:<n>" with 1 <= n <= 255. It never carries Git output,
// paths, URLs or credentials: every byte is chosen by worker code, not by input.
const MaxSetupDetail = 64

// HeaderReceiptDetail is sent by a Controller that understands
// TurnReceipt.ErrorDetail. A worker returns the detail only to such a peer, so
// an older Controller's strict decoder never sees the unknown field.
const HeaderReceiptDetail = "X-Homelab-Receipt-Detail"
const ReceiptDetailVersion = "1"

// InternalSetupDetail is the fixed detail for a cause outside the vocabulary.
const InternalSetupDetail = "internal/internal"

// SetupStages names where setup stopped.
var SetupStages = []string{
	"tools",           // start-up tool preflight
	"workspace",       // attempt workspace path or parent
	"home",            // CODEX_HOME configuration
	"route",           // model route configuration
	"source.policy",   // repository policy or allowlist
	"source.scratch",  // private scratch reservation
	"source.fetch",    // init and fetch of the pinned commit
	"source.verify",   // pack, index and fsck checks
	"source.resolve",  // pinned object is not the approved commit
	"source.budget",   // checkout size budget, including filters
	"source.checkout", // clone, checkout and HEAD read-back
	"codex.login",     // native route login
	"codex.app_server",
	"internal",
}

// SetupClasses names why. git_exit additionally carries the exit code.
var SetupClasses = []string{
	"tool_unsupported:git",
	"tool_unsupported:prlimit",
	"tool_unsupported:codex",
	"git_exit",
	"timeout",
	"cancelled",
	"resource_limit",
	"output_limit",
	"cleanup_unknown",
	"denied",
	"not_found",
	"invalid",
	"unavailable",
	"internal",
}

func inList(v string, list []string) bool {
	for _, item := range list {
		if v == item {
			return true
		}
	}
	return false
}

// ValidSetupDetail reports whether v belongs to the enumerated vocabulary.
func ValidSetupDetail(v string) bool {
	if v == "" || len(v) > MaxSetupDetail {
		return false
	}
	stage, class, ok := strings.Cut(v, "/")
	if !ok || !inList(stage, SetupStages) {
		return false
	}
	if code, isExit := strings.CutPrefix(class, "git_exit:"); isExit {
		n, err := strconv.Atoi(code)
		return err == nil && n >= 1 && n <= 255 && strconv.Itoa(n) == code
	}
	return class != "git_exit" && inList(class, SetupClasses)
}

// SetupDetail builds a detail; anything outside the vocabulary collapses to
// InternalSetupDetail rather than producing an invalid receipt.
func SetupDetail(stage, class string, exitCode int) string {
	v := stage + "/" + class
	if class == "git_exit" {
		v += ":" + strconv.Itoa(exitCode)
	}
	if !ValidSetupDetail(v) {
		return InternalSetupDetail
	}
	return v
}

// ForPeer returns the receipt as a peer of the given capability may see it.
func (r TurnReceipt) ForPeer(detail bool) TurnReceipt {
	if !detail {
		r.ErrorDetail = ""
	}
	return r
}
