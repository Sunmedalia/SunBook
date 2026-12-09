package acp

import (
	"encoding/json"
	"fmt"
)

const (
	// ProtocolVersion is the ACP major protocol version supported by this client.
	ProtocolVersion = 1

	// Client -> Agent JSON-RPC methods.
	MethodInitialize             = "initialize"
	MethodAuthenticate           = "authenticate"
	MethodSessionNew             = "session/new"
	MethodSessionLoad            = "session/load"
	MethodSessionList            = "session/list"
	MethodSessionPrompt          = "session/prompt"
	MethodSessionCancel          = "session/cancel"
	MethodSessionSetMode         = "session/set_mode"
	MethodSessionSetModel        = "session/set_model"
	MethodSessionSetConfigOption = "session/set_config_option"

	// Agent -> Client JSON-RPC notifications & requests.
	MethodSessionUpdate            = "session/update"
	MethodSessionRequestPermission = "session/request_permission"
	MethodFSReadTextFile           = "fs/read_text_file"
	MethodFSWriteTextFile          = "fs/write_text_file"
	MethodTerminalCreate           = "terminal/create"
	MethodTerminalOutput           = "terminal/output"
	MethodTerminalWaitForExit      = "terminal/wait_for_exit"
	MethodTerminalKill             = "terminal/kill"
	MethodTerminalRelease          = "terminal/release"

	// StopReason values returned by session/prompt.
	StopReasonEndTurn         = "end_turn"
	StopReasonMaxTokens       = "max_tokens"
	StopReasonMaxTurnRequests = "max_turn_requests"
	StopReasonRefusal         = "refusal"
	StopReasonCancelled       = "cancelled"

	// SessionUpdate discriminators.
	UpdateAgentMessageChunk       = "agent_message_chunk"
	UpdateAgentThoughtChunk       = "agent_thought_chunk"
	UpdateUserMessageChunk        = "user_message_chunk"
	UpdatePlan                    = "plan"
	UpdateToolCall                = "tool_call"
	UpdateToolCallUpdate          = "tool_call_update"
	UpdateAvailableCommandsUpdate = "available_commands_update"
	UpdateCurrentModeUpdate       = "current_mode_update"
	UpdateConfigOptionUpdate      = "config_option_update"

	// PermissionOption kinds.
	PermissionAllowOnce    = "allow_once"
	PermissionAllowAlways  = "allow_always"
	PermissionRejectOnce   = "reject_once"
	PermissionRejectAlways = "reject_always"

	// PermissionOutcome discriminators.
	OutcomeSelected  = "selected"
	OutcomeCancelled = "cancelled"
)

// ClientInfo identifies the editor client or agent implementation during initialize.
type ClientInfo struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Version string `json:"version"`
}

// FileSystemCapabilities advertises client-hosted file read/write support (ACP v1).
type FileSystemCapabilities struct {
	ReadTextFile  bool `json:"readTextFile,omitempty"`
	WriteTextFile bool `json:"writeTextFile,omitempty"`
}

// ClientCapabilities advertises what host features the editor supports.
type ClientCapabilities struct {
	FS       *FileSystemCapabilities `json:"fs,omitempty"`
	Terminal bool                    `json:"terminal,omitempty"`
	Meta     map[string]any          `json:"_meta,omitempty"`
}

type InitializeParams struct {
	ProtocolVersion    int                `json:"protocolVersion"`
	ClientCapabilities ClientCapabilities `json:"clientCapabilities"`
	ClientInfo         *ClientInfo        `json:"clientInfo,omitempty"`
}

type PromptCapabilities struct {
	Image           bool `json:"image,omitempty"`
	Audio           bool `json:"audio,omitempty"`
	EmbeddedContext bool `json:"embeddedContext,omitempty"`
}

type SessionListCapabilities struct{}

type SessionCapabilities struct {
	List *SessionListCapabilities `json:"list,omitempty"`
}

type AgentCapabilities struct {
	LoadSession         bool                `json:"loadSession,omitempty"`
	PromptCapabilities  PromptCapabilities  `json:"promptCapabilities,omitempty"`
	SessionCapabilities SessionCapabilities `json:"sessionCapabilities,omitempty"`
	Meta                map[string]any      `json:"_meta,omitempty"`
}

type AuthMethod struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type InitializeResult struct {
	ProtocolVersion   int               `json:"protocolVersion"`
	AgentCapabilities AgentCapabilities `json:"agentCapabilities"`
	AgentInfo         *ClientInfo       `json:"agentInfo,omitempty"`
	AuthMethods       []AuthMethod      `json:"authMethods,omitempty"`
}

type AuthenticateParams struct {
	MethodID string `json:"methodId"`
}

type SessionNewParams struct {
	CWD        string           `json:"cwd"`
	MCPServers []map[string]any `json:"mcpServers"`
}

type SessionLoadParams struct {
	SessionID  string           `json:"sessionId"`
	CWD        string           `json:"cwd"`
	MCPServers []map[string]any `json:"mcpServers"`
}

type SessionListParams struct {
	CWD    string `json:"cwd,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

type SessionInfo struct {
	SessionID string         `json:"sessionId"`
	CWD       string         `json:"cwd,omitempty"`
	Title     string         `json:"title,omitempty"`
	UpdatedAt string         `json:"updatedAt,omitempty"`
	Meta      map[string]any `json:"_meta,omitempty"`
}

type SessionListResult struct {
	Sessions   []SessionInfo `json:"sessions"`
	NextCursor string        `json:"nextCursor,omitempty"`
}

type SessionMode struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type SessionModeState struct {
	CurrentModeID  string        `json:"currentModeId"`
	AvailableModes []SessionMode `json:"availableModes,omitempty"`
}

type SessionModel struct {
	ModelID     string `json:"modelId"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type SessionModelState struct {
	CurrentModelID  string         `json:"currentModelId"`
	AvailableModels []SessionModel `json:"availableModels,omitempty"`
}

type SessionSetModelParams struct {
	SessionID string `json:"sessionId"`
	ModelID   string `json:"modelId"`
}

type ConfigOptionValue struct {
	Value       string `json:"value"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Group       string `json:"group,omitempty"`
}

type SessionConfigOption struct {
	ID           string              `json:"id"`
	Name         string              `json:"name"`
	Description  string              `json:"description,omitempty"`
	Category     string              `json:"category,omitempty"`
	Type         string              `json:"type,omitempty"`
	CurrentValue string              `json:"currentValue"`
	Options      []ConfigOptionValue `json:"options,omitempty"`
}

// UnmarshalJSON decodes ACP v1 SessionConfigOption payloads, supporting both flat
// option lists ([{value, name, description}]) and grouped option lists
// ([{group, name, options: [{value, name, description}]}]), as well as boolean/scalar currentValue.
func (o *SessionConfigOption) UnmarshalJSON(data []byte) error {
	var raw struct {
		ID           string            `json:"id"`
		Name         string            `json:"name"`
		Description  string            `json:"description"`
		Category     string            `json:"category"`
		Type         string            `json:"type"`
		CurrentValue json.RawMessage   `json:"currentValue"`
		Options      []json.RawMessage `json:"options"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	o.ID = raw.ID
	o.Name = raw.Name
	o.Description = raw.Description
	o.Category = raw.Category
	o.Type = raw.Type
	if len(raw.CurrentValue) > 0 && string(raw.CurrentValue) != "null" {
		var s string
		if json.Unmarshal(raw.CurrentValue, &s) == nil {
			o.CurrentValue = s
		} else {
			o.CurrentValue = string(raw.CurrentValue)
		}
	}
	var flat []ConfigOptionValue
	for _, entry := range raw.Options {
		var grp struct {
			Group   string              `json:"group"`
			Name    string              `json:"name"`
			Options []ConfigOptionValue `json:"options"`
		}
		if json.Unmarshal(entry, &grp) == nil && len(grp.Options) > 0 {
			groupLabel := grp.Name
			if groupLabel == "" {
				groupLabel = grp.Group
			}
			for _, sub := range grp.Options {
				if sub.Group == "" {
					sub.Group = groupLabel
				}
				flat = append(flat, sub)
			}
			continue
		}
		var val ConfigOptionValue
		if json.Unmarshal(entry, &val) == nil && (val.Value != "" || val.Name != "") {
			flat = append(flat, val)
		}
	}
	if len(flat) == 0 && o.Type == "boolean" {
		flat = []ConfigOptionValue{
			{Value: "true", Name: "On"},
			{Value: "false", Name: "Off"},
		}
	}
	o.Options = flat
	return nil
}

// EffectiveLabel returns a concise human-readable label for this config option's current value.
func (o SessionConfigOption) EffectiveValueLabel() string {
	for _, opt := range o.Options {
		if opt.Value == o.CurrentValue && opt.Name != "" {
			return opt.Name
		}
	}
	if o.CurrentValue != "" {
		return o.CurrentValue
	}
	return "default"
}

type SessionNewResult struct {
	SessionID     string                `json:"sessionId"`
	Modes         *SessionModeState     `json:"modes,omitempty"`
	Models        *SessionModelState    `json:"models,omitempty"`
	ConfigOptions []SessionConfigOption `json:"configOptions,omitempty"`
}

type SessionLoadResult struct {
	Modes         *SessionModeState     `json:"modes,omitempty"`
	Models        *SessionModelState    `json:"models,omitempty"`
	ConfigOptions []SessionConfigOption `json:"configOptions,omitempty"`
}

type SessionSetModeParams struct {
	SessionID string `json:"sessionId"`
	ModeID    string `json:"modeId"`
}

type SessionSetConfigOptionParams struct {
	SessionID string `json:"sessionId"`
	ConfigID  string `json:"configId"`
	Value     string `json:"value"`
}

type SessionSetConfigOptionResult struct {
	ConfigOptions []SessionConfigOption `json:"configOptions,omitempty"`
}

type SessionCancelParams struct {
	SessionID string `json:"sessionId"`
}

// ContentBlock is compatible with MCP/ACP content blocks for prompts, responses, and tool output.
type ContentBlock struct {
	Type        string            `json:"type"` // "text" | "resource" | "resource_link" | "image" | "audio"
	Text        string            `json:"text,omitempty"`
	URI         string            `json:"uri,omitempty"`
	Name        string            `json:"name,omitempty"`
	Title       string            `json:"title,omitempty"`
	Description string            `json:"description,omitempty"`
	MimeType    string            `json:"mimeType,omitempty"`
	Resource    *EmbeddedResource `json:"resource,omitempty"`
}

type EmbeddedResource struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
	Blob     string `json:"blob,omitempty"`
}

type SessionPromptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []ContentBlock `json:"prompt"`
}

type SessionPromptResult struct {
	StopReason string `json:"stopReason"`
}

// --- session/update notification payload ---

type SessionUpdateNotification struct {
	SessionID string          `json:"sessionId"`
	Update    json.RawMessage `json:"update"`
}

type ToolCallLocation struct {
	Path string `json:"path"`
	Line *int   `json:"line,omitempty"`
}

type ToolCallContent struct {
	Type       string        `json:"type"` // "content" | "diff" | "terminal"
	Content    *ContentBlock `json:"content,omitempty"`
	Path       string        `json:"path,omitempty"`
	OldText    *string       `json:"oldText,omitempty"`
	NewText    string        `json:"newText,omitempty"`
	TerminalID string        `json:"terminalId,omitempty"`
}

type PlanEntry struct {
	Content  string `json:"content"`
	Priority string `json:"priority,omitempty"`
	Status   string `json:"status"` // "pending" | "in_progress" | "completed"
}

type AvailableCommand struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Input       *struct {
		Hint string `json:"hint,omitempty"`
	} `json:"input,omitempty"`
}

// ToolCallUpdatePayload carries fields for both "tool_call" and "tool_call_update" notifications.
type ToolCallUpdatePayload struct {
	ToolCallID string             `json:"toolCallId"`
	Title      *string            `json:"title,omitempty"`
	Kind       *string            `json:"kind,omitempty"`
	Status     *string            `json:"status,omitempty"` // "pending" | "in_progress" | "completed" | "failed"
	Locations  []ToolCallLocation `json:"locations,omitempty"`
	Content    []ToolCallContent  `json:"content,omitempty"`
	RawInput   json.RawMessage    `json:"rawInput,omitempty"`
	RawOutput  json.RawMessage    `json:"rawOutput,omitempty"`
}

// ParsedUpdate is the decoded representation of a session/update notification.
type ParsedUpdate struct {
	Kind              string
	MessageID         string
	Content           *ContentBlock
	Plan              []PlanEntry
	ToolCall          *ToolCallUpdatePayload
	AvailableCommands []AvailableCommand
	CurrentModeID     string
	ConfigOptions     []SessionConfigOption
	Raw               json.RawMessage
}

// ParseSessionUpdate decodes the discriminated "update" object inside session/update.
// Unknown update kinds are preserved in Kind + Raw for forward compatibility.
func ParseSessionUpdate(raw json.RawMessage) (ParsedUpdate, error) {
	if len(raw) == 0 {
		return ParsedUpdate{}, fmt.Errorf("empty session update payload")
	}
	var head struct {
		SessionUpdate string `json:"sessionUpdate"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return ParsedUpdate{}, fmt.Errorf("decode sessionUpdate discriminator: %w", err)
	}
	out := ParsedUpdate{
		Kind: head.SessionUpdate,
		Raw:  append(json.RawMessage(nil), raw...),
	}
	switch head.SessionUpdate {
	case UpdateAgentMessageChunk, UpdateAgentThoughtChunk, UpdateUserMessageChunk:
		var chunk struct {
			MessageID string        `json:"messageId,omitempty"`
			Content   *ContentBlock `json:"content"`
		}
		if err := json.Unmarshal(raw, &chunk); err != nil {
			return ParsedUpdate{}, err
		}
		out.MessageID = chunk.MessageID
		out.Content = chunk.Content
	case UpdatePlan:
		var plan struct {
			Entries []PlanEntry `json:"entries"`
		}
		if err := json.Unmarshal(raw, &plan); err != nil {
			return ParsedUpdate{}, err
		}
		out.Plan = plan.Entries
	case UpdateToolCall, UpdateToolCallUpdate:
		var tc ToolCallUpdatePayload
		if err := json.Unmarshal(raw, &tc); err != nil {
			return ParsedUpdate{}, err
		}
		out.ToolCall = &tc
	case UpdateAvailableCommandsUpdate:
		var cmds struct {
			AvailableCommands []AvailableCommand `json:"availableCommands"`
		}
		if err := json.Unmarshal(raw, &cmds); err != nil {
			return ParsedUpdate{}, err
		}
		out.AvailableCommands = cmds.AvailableCommands
	case UpdateCurrentModeUpdate:
		var mode struct {
			CurrentModeID string `json:"currentModeId"`
		}
		if err := json.Unmarshal(raw, &mode); err != nil {
			return ParsedUpdate{}, err
		}
		out.CurrentModeID = mode.CurrentModeID
	case UpdateConfigOptionUpdate:
		var cfg struct {
			ConfigOptions []SessionConfigOption `json:"configOptions"`
		}
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return ParsedUpdate{}, err
		}
		out.ConfigOptions = cfg.ConfigOptions
	}
	return out, nil
}

// --- session/request_permission ---

type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

type ToolCallSummary struct {
	ToolCallID string             `json:"toolCallId"`
	Title      string             `json:"title,omitempty"`
	Kind       string             `json:"kind,omitempty"`
	Status     string             `json:"status,omitempty"`
	Locations  []ToolCallLocation `json:"locations,omitempty"`
	Content    []ToolCallContent  `json:"content,omitempty"`
	RawInput   json.RawMessage    `json:"rawInput,omitempty"`
}

type RequestPermissionParams struct {
	SessionID string             `json:"sessionId"`
	ToolCall  ToolCallSummary    `json:"toolCall"`
	Options   []PermissionOption `json:"options"`
}

// PermissionOutcome uses ACP's nested discriminator format:
// {"outcome": {"outcome": "selected", "optionId": "..."}} or {"outcome": {"outcome": "cancelled"}}.
type PermissionOutcome struct {
	Outcome  string `json:"outcome"`
	OptionID string `json:"optionId,omitempty"`
}

type RequestPermissionResult struct {
	Outcome PermissionOutcome `json:"outcome"`
}

func SelectedPermissionResult(optionID string) RequestPermissionResult {
	return RequestPermissionResult{
		Outcome: PermissionOutcome{
			Outcome:  OutcomeSelected,
			OptionID: optionID,
		},
	}
}

func CancelledPermissionResult() RequestPermissionResult {
	return RequestPermissionResult{
		Outcome: PermissionOutcome{
			Outcome: OutcomeCancelled,
		},
	}
}

// --- fs/* client-hosted methods ---

type ReadTextFileParams struct {
	SessionID string `json:"sessionId"`
	Path      string `json:"path"`
	Line      *int   `json:"line,omitempty"`
	Limit     *int   `json:"limit,omitempty"`
}

type ReadTextFileResult struct {
	Content string `json:"content"`
}

type WriteTextFileParams struct {
	SessionID string `json:"sessionId"`
	Path      string `json:"path"`
	Content   string `json:"content"`
}

// --- terminal/* client-hosted methods ---

type EnvVariable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type TerminalCreateParams struct {
	SessionID       string        `json:"sessionId"`
	Command         string        `json:"command"`
	Args            []string      `json:"args,omitempty"`
	Env             []EnvVariable `json:"env,omitempty"`
	CWD             string        `json:"cwd,omitempty"`
	OutputByteLimit *int          `json:"outputByteLimit,omitempty"`
}

type TerminalCreateResult struct {
	TerminalID string `json:"terminalId"`
}

type TerminalIDParams struct {
	SessionID  string `json:"sessionId"`
	TerminalID string `json:"terminalId"`
}

type TerminalExitStatus struct {
	ExitCode *int   `json:"exitCode,omitempty"`
	Signal   string `json:"signal,omitempty"`
}

type TerminalOutputResult struct {
	Output     string              `json:"output"`
	Truncated  bool                `json:"truncated"`
	ExitStatus *TerminalExitStatus `json:"exitStatus,omitempty"`
}

type TerminalWaitForExitResult struct {
	ExitCode *int   `json:"exitCode,omitempty"`
	Signal   string `json:"signal,omitempty"`
}
