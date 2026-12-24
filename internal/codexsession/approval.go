package codexsession

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

var ErrUnsupportedApproval = errors.New("unsupported App Server approval request")

const (
	maxApprovalCommandBytes = 16 << 10
	maxApprovalPathBytes    = 4 << 10
	maxApprovalReasonBytes  = 4 << 10
)

// ApprovalRequest contains only the fields needed to render an approval. It
// intentionally omits arbitrary App Server payloads and permission profiles.
type ApprovalRequest struct {
	RequestID json.RawMessage `json:"-"`
	PublicID  string          `json:"id"`
	Method    string          `json:"method"`
	ThreadID  string          `json:"threadId"`
	TurnID    string          `json:"turnId"`
	ItemID    string          `json:"itemId"`
	Kind      string          `json:"kind,omitempty"`
	Command   string          `json:"command,omitempty"`
	CWD       string          `json:"cwd,omitempty"`
	Reason    string          `json:"reason,omitempty"`
	Decisions []string        `json:"decisions"`
}

// commandApprovalParams holds what this backend reads of a command approval.
// availableDecisions and additionalPermissions are marked experimental upstream and
// are absent from the schema generated without --experimental. The App Server
// (observed with codex-cli 0.177.4) sends availableDecisions to every client, but
// additionalPermissions only to one that declared experimentalApi, as Initialize
// does; from any other client it hides the field without a trace.
type commandApprovalParams struct {
	Command                *string           `json:"command"`
	CWD                    *string           `json:"cwd"`
	Kind                   string            `json:"kind"`
	AvailableDecisions     []json.RawMessage `json:"availableDecisions"`
	AdditionalPermissions  json.RawMessage   `json:"additionalPermissions"`
	NetworkApprovalContext json.RawMessage   `json:"networkApprovalContext"`
}

// decisions is the one rule for what a command approval may be answered with; none
// means that the request is unsupported. accept and cancel must be listed by the
// server. decline refuses the command and lets the turn go on; the server accepts
// it without listing it, so it is offered with any of the three. A request for
// additional permissions or for access to a network host is unsupported, because
// the card cannot show what it would grant.
func (p commandApprovalParams) decisions() []string {
	if isSet(p.AdditionalPermissions) || isSet(p.NetworkApprovalContext) {
		return nil
	}
	var listed []string
	for _, raw := range p.AvailableDecisions {
		var decision string
		if json.Unmarshal(raw, &decision) == nil && isEphemeralDecision(decision) {
			listed = append(listed, decision)
		}
	}
	if len(listed) == 0 {
		return nil
	}
	var decisions []string
	for _, decision := range []string{"accept", "decline", "cancel"} {
		if decision == "decline" || slices.Contains(listed, decision) {
			decisions = append(decisions, decision)
		}
	}
	return decisions
}

// fileChangeDecisions is the same rule for a file change, which lists no decisions.
// With grantRoot it asks for writes below a directory for the rest of the session,
// which the card does not say.
func fileChangeDecisions(params json.RawMessage) ([]string, error) {
	var request struct {
		GrantRoot json.RawMessage `json:"grantRoot"`
	}
	if err := json.Unmarshal(params, &request); err != nil {
		return nil, fmt.Errorf("decode file change approval: %w", err)
	}
	if isSet(request.GrantRoot) {
		return nil, nil
	}
	return []string{"accept", "decline", "cancel"}, nil
}

func isSet(value json.RawMessage) bool {
	return len(value) != 0 && string(value) != "null"
}

func ParseApprovalRequest(request ServerRequest) (ApprovalRequest, error) {
	approval := ApprovalRequest{
		RequestID: append(json.RawMessage(nil), request.ID...),
		PublicID:  base64.RawURLEncoding.EncodeToString(request.ID),
		Method:    request.Method,
	}
	var common struct {
		ThreadID string `json:"threadId"`
		TurnID   string `json:"turnId"`
		ItemID   string `json:"itemId"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(request.Params, &common); err != nil {
		return ApprovalRequest{}, fmt.Errorf("decode App Server approval metadata: %w", err)
	}
	approval.ThreadID, approval.TurnID, approval.ItemID, approval.Reason = common.ThreadID, common.TurnID, common.ItemID, common.Reason
	if common.ThreadID == "" || common.TurnID == "" || common.ItemID == "" || len(common.Reason) > maxApprovalReasonBytes {
		return approval, ErrUnsupportedApproval
	}
	switch request.Method {
	case "item/commandExecution/requestApproval":
		var params commandApprovalParams
		if err := json.Unmarshal(request.Params, &params); err != nil {
			return ApprovalRequest{}, fmt.Errorf("decode command approval: %w", err)
		}
		approval.Kind = params.Kind
		if params.Command != nil {
			approval.Command = *params.Command
		}
		if params.CWD != nil {
			approval.CWD = *params.CWD
		}
		if len(approval.Command) > maxApprovalCommandBytes || len(approval.CWD) > maxApprovalPathBytes {
			return approval, ErrUnsupportedApproval
		}
		approval.Decisions = params.decisions()
		if len(approval.Decisions) == 0 {
			return approval, ErrUnsupportedApproval
		}
	case "item/fileChange/requestApproval":
		decisions, err := fileChangeDecisions(request.Params)
		if err != nil {
			return ApprovalRequest{}, err
		}
		if len(decisions) == 0 {
			return approval, ErrUnsupportedApproval
		}
		approval.Decisions = decisions
	case "item/permissions/requestApproval":
		return approval, ErrUnsupportedApproval
	default:
		return approval, ErrUnsupportedApproval
	}
	return approval, nil
}

func BuildApprovalResponse(method string, params json.RawMessage, decision string) (any, error) {
	if !isEphemeralDecision(decision) {
		return nil, errors.New("approval decision is unsupported or persists beyond this request")
	}
	allowed := false
	switch method {
	case "item/commandExecution/requestApproval":
		var request commandApprovalParams
		if err := json.Unmarshal(params, &request); err != nil {
			return nil, fmt.Errorf("decode command approval decisions: %w", err)
		}
		allowed = slices.Contains(request.decisions(), decision)
	case "item/fileChange/requestApproval":
		decisions, err := fileChangeDecisions(params)
		if err != nil {
			return nil, err
		}
		allowed = slices.Contains(decisions, decision)
	default:
		return nil, ErrUnsupportedApproval
	}
	if !allowed {
		return nil, errors.New("approval decision was not offered for this request")
	}
	return map[string]string{"decision": decision}, nil
}

func isEphemeralDecision(decision string) bool {
	switch decision {
	case "accept", "decline", "cancel":
		return true
	default:
		return false
	}
}
