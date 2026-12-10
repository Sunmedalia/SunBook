package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"sunbook/internal/agent"
	"sunbook/internal/config"
)

// HookDecision represents the structured outcome returned by a lifecycle hook.
type HookDecision struct {
	Decision string `json:"decision,omitempty"` // "allow" (default) | "deny" | "ask"
	Reason   string `json:"reason,omitempty"`
	Feedback string `json:"feedback,omitempty"`
}

// HookRunner executes user/project configured deterministic lifecycle hooks
// strictly in trusted, non-read-only local workspaces without shell invocation.
type HookRunner struct {
	root     string
	readOnly bool
	isRemote bool
	hooks    []config.AgentHookConfig
}

func NewHookRunner(root string, readOnly, isRemote bool, hooks []config.AgentHookConfig) *HookRunner {
	return &HookRunner{
		root:     root,
		readOnly: readOnly,
		isRemote: isRemote,
		hooks:    append([]config.AgentHookConfig(nil), hooks...),
	}
}

// RunEvent executes all enabled hooks matching event and toolName in order.
// A non-zero exit code or {"decision":"deny"} short-circuits PreToolUse.
func (r *HookRunner) RunEvent(ctx context.Context, event, toolName string, payload map[string]any) HookDecision {
	if r == nil || r.readOnly || r.isRemote || len(r.hooks) == 0 {
		return HookDecision{Decision: "allow"}
	}
	var feedbacks []string
	for _, h := range r.hooks {
		if h.Disabled || h.Event != event {
			continue
		}
		if h.MatchTool != "" && h.MatchTool != "*" && h.MatchTool != toolName {
			continue
		}
		dec := r.execOne(ctx, h, event, toolName, payload)
		dec.Decision = normalizeDecision(dec.Decision, event)
		if dec.Feedback != "" {
			feedbacks = append(feedbacks, dec.Feedback)
		}
		switch dec.Decision {
		case "deny":
			if dec.Reason == "" {
				dec.Reason = fmt.Sprintf("blocked by %s hook (%s)", event, h.Command)
			}
			return dec
		case "ask":
			return dec
		}
	}
	return HookDecision{
		Decision: "allow",
		Feedback: strings.Join(feedbacks, "\n"),
	}
}

func (r *HookRunner) execOne(ctx context.Context, h config.AgentHookConfig, event, toolName string, payload map[string]any) HookDecision {
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(h.EffectiveTimeoutSec())*time.Second)
	defer cancel()

	inObj := map[string]any{
		"event":     event,
		"tool":      toolName,
		"workspace": r.root,
		"payload":   payload,
	}
	rawIn, _ := json.Marshal(inObj)

	cmd := exec.CommandContext(runCtx, h.Command, h.Args...)
	agent.ConfigureBackgroundCmd(cmd)
	cmd.Dir = r.root
	cmd.WaitDelay = 500 * time.Millisecond
	cmd.Stdin = bytes.NewReader(rawIn)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Start()
	if err == nil {
		procJob := agent.AttachProcessJob(cmd)
		stopCancel := context.AfterFunc(runCtx, func() { _ = procJob.Close() })
		err = cmd.Wait()
		stopCancel()
		_ = procJob.Close()
	}

	outStr := strings.TrimSpace(stdout.String())
	errStr := strings.TrimSpace(stderr.String())
	if outStr != "" && strings.HasPrefix(outStr, "{") {
		var dec HookDecision
		if json.Unmarshal([]byte(outStr), &dec) == nil {
			dec.Decision = strings.ToLower(strings.TrimSpace(dec.Decision))
			if dec.Feedback == "" && errStr != "" {
				dec.Feedback = errStr
			}
			if err != nil && event == "PreToolUse" {
				// Fail closed: a failing PreToolUse hook always denies, whatever its stdout says.
				dec.Decision = "deny"
				if dec.Reason == "" {
					dec.Reason = firstNonEmpty(errStr, err.Error())
				}
				return dec
			}
			if dec.Decision == "" {
				// Implicit allow only for a successful hook; failed non-gating hooks surface feedback.
				dec.Decision = "allow"
				if err != nil && dec.Feedback == "" {
					dec.Feedback = fmt.Sprintf("Hook %s (%s) reported: %s", event, h.Command, err.Error())
				}
			}
			return dec
		}
	}
	if err != nil {
		reason := errStr
		if reason == "" {
			reason = outStr
		}
		if reason == "" {
			reason = err.Error()
		}
		if event == "PreToolUse" {
			return HookDecision{Decision: "deny", Reason: reason}
		}
		return HookDecision{Decision: "allow", Feedback: fmt.Sprintf("Hook %s (%s) reported: %s", event, h.Command, reason)}
	}
	fb := outStr
	if fb == "" {
		fb = errStr
	}
	return HookDecision{Decision: "allow", Feedback: fb}
}

// normalizeDecision lowercases a hook decision. For the PreToolUse gate any
// unrecognized decision fails closed to "deny".
func normalizeDecision(d, event string) string {
	d = strings.ToLower(strings.TrimSpace(d))
	switch d {
	case "", "allow":
		return "allow"
	case "deny", "ask":
		return d
	}
	if event == "PreToolUse" {
		return "deny"
	}
	return "allow"
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
