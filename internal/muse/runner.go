package muse

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

type ResponsesClient interface {
	CreateResponse(context.Context, Request) (Response, error)
}

type Event struct {
	Method string
	Params json.RawMessage
}

type RunResult struct {
	ResponseID string
	Text       string
	Events     []Event
}

type Runner struct {
	Client             ResponsesClient
	Terminal           *Terminal
	Model              string
	ReasoningEffort    string
	MaxTurns           int
	ManualContinuation bool
	// RequestTimeout bounds each provider request, from sending it to reading
	// the whole reply. Zero or less means defaultRequestTimeout.
	RequestTimeout time.Duration
}

const (
	defaultMaxTurns = 32
	// Requests are not streamed, so a provider stays silent while a model reasons
	// at max or xhigh effort, which can take several minutes. Fifteen minutes
	// leaves room for that and still ends a request that is never answered.
	defaultRequestTimeout = 15 * time.Minute
)

func NewRunner(client ResponsesClient, terminal *Terminal, model string) *Runner {
	return &Runner{Client: client, Terminal: terminal, Model: model, MaxTurns: defaultMaxTurns, RequestTimeout: defaultRequestTimeout}
}

func (r *Runner) Run(ctx context.Context, prompt string) (RunResult, error) {
	if r == nil || r.Client == nil {
		return RunResult{}, errors.New("Muse Responses client is required")
	}
	if r.Terminal == nil {
		return RunResult{}, errors.New("Muse terminal is required")
	}
	if strings.TrimSpace(r.Model) == "" {
		return RunResult{}, errors.New("Muse model is required")
	}
	if strings.TrimSpace(prompt) == "" {
		return RunResult{}, errors.New("Muse prompt is required")
	}
	maxTurns := r.MaxTurns
	if maxTurns <= 0 {
		maxTurns = defaultMaxTurns
	}
	request := Request{
		Model:           r.Model,
		Input:           []InputItem{{Role: "user", Text: prompt}},
		Tools:           []Tool{terminalTool()},
		Store:           false,
		Reasoning:       reasoningConfig(r.ReasoningEffort),
		ReasoningEffort: r.ReasoningEffort,
	}
	history := append([]InputItem(nil), request.Input...)
	result := RunResult{}
	for turn := 0; turn < maxTurns; turn++ {
		response, err := r.createResponse(ctx, request)
		if err != nil {
			return RunResult{}, fmt.Errorf("Muse Responses request: %w", err)
		}
		result.ResponseID = response.ID
		result.Events = append(result.Events, event("muse.response", map[string]any{"id": response.ID, "status": response.Status})...)
		calls := response.ToolCalls()
		if len(calls) == 0 {
			if response.Status != "" && response.Status != "completed" {
				return RunResult{}, fmt.Errorf("Muse response completed without terminal call: status=%s", response.Status)
			}
			result.Text = response.FinalText()
			result.Events = append(result.Events, event("muse.completed", map[string]any{"id": response.ID, "text": result.Text})...)
			return result, nil
		}
		outputs := make([]InputItem, 0, len(calls))
		for _, call := range calls {
			if call.Name != "terminal" {
				return RunResult{}, fmt.Errorf("unsupported Muse tool %q; only terminal is allowed", call.Name)
			}
			var arguments struct {
				Command string `json:"command"`
			}
			if err := json.Unmarshal([]byte(call.Arguments), &arguments); err != nil {
				return RunResult{}, fmt.Errorf("decode terminal tool arguments: %w", err)
			}
			if strings.TrimSpace(arguments.Command) == "" {
				return RunResult{}, errors.New("terminal tool command is required")
			}
			toolResult, err := r.Terminal.Run(ctx, arguments.Command)
			if err != nil {
				toolResult = failedToolResult(toolResult, err, r.Terminal.MaxOutputBytes)
			}
			encoded, marshalErr := json.Marshal(toolResult)
			if marshalErr != nil {
				return RunResult{}, fmt.Errorf("encode terminal tool result: %w", marshalErr)
			}
			outputs = append(outputs, InputItem{Type: "function_call_output", CallID: call.CallID, Output: string(encoded)})
			result.Events = append(result.Events, event("muse.tool_call", map[string]any{"call_id": call.CallID, "name": call.Name})...)
			result.Events = append(result.Events, event("muse.tool_result", toolResult)...)
		}
		if r.ManualContinuation {
			for _, call := range calls {
				history = append(history, InputItem{Type: "function_call", CallID: call.CallID, Name: call.Name, Arguments: call.Arguments})
			}
			history = append(history, outputs...)
			request = Request{Model: r.Model, Input: history, Tools: []Tool{terminalTool()}, Store: false, Reasoning: reasoningConfig(r.ReasoningEffort), ReasoningEffort: r.ReasoningEffort}
			continue
		}
		request = Request{Model: r.Model, Input: outputs, PreviousResponseID: response.ID, Tools: []Tool{terminalTool()}, Store: false, Reasoning: reasoningConfig(r.ReasoningEffort), ReasoningEffort: r.ReasoningEffort}
	}
	return RunResult{}, fmt.Errorf("Muse Responses turn limit reached: %d", maxTurns)
}

// createResponse sends one provider request under its own time limit. A request
// that runs into the limit may still have been processed, so its error ends the
// run like any other failed request; it is never sent again.
func (r *Runner) createResponse(ctx context.Context, request Request) (Response, error) {
	timeout := r.RequestTimeout
	if timeout <= 0 {
		timeout = defaultRequestTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return r.Client.CreateResponse(ctx, request)
}

// failedToolResult keeps what a failed command printed. An ordinary non-zero
// exit is already fully described by its exit code and output. Every other
// failure (rejection, timeout, signal, start error) is reported in Stderr with a
// non-zero exit code; captured stderr gives way so the note adds nothing to limit.
func failedToolResult(result ToolResult, err error, limit int) ToolResult {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && result.ExitCode != 0 {
		return result
	}
	if result.ExitCode == 0 {
		result.ExitCode = 1
	}
	note := err.Error()
	if result.Stderr != "" {
		note = "\n" + note
	}
	if keep := max(0, limit-len(note)); len(result.Stderr) > keep {
		result.Stderr = result.Stderr[:keep]
		result.Truncated = true
	}
	result.Stderr += note
	return result
}

func reasoningConfig(effort string) *Reasoning {
	if strings.TrimSpace(effort) == "" {
		return nil
	}
	return &Reasoning{Effort: effort}
}

func terminalTool() Tool {
	return Tool{
		Type:        "function",
		Name:        "terminal",
		Description: "Run one bounded shell command in the attempt workspace.",
		Parameters: map[string]any{
			"type":                 "object",
			"properties":           map[string]any{"command": map[string]any{"type": "string"}},
			"required":             []string{"command"},
			"additionalProperties": false,
		},
	}
}

func event(method string, value any) []Event {
	params, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return []Event{{Method: method, Params: params}}
}
