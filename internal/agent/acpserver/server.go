// Package acpserver exposes SunBook's built-in Native Agent Harness as a
// standard ACP v1 JSON-RPC 2.0 server over stdio or any bidirectional stream.
package acpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/acp"
	"sunbook/internal/agent"
	"sunbook/internal/agent/harness"
	"sunbook/internal/agent/llm"
	"sunbook/internal/config"
)

// Options configures an ACP server backed by SunBook's Native Agent Harness.
type Options struct {
	Version          string
	Config           config.NativeAgentConfig
	Secrets          map[string]string
	ProviderID       string
	ProviderCfg      config.LLMProviderConfig
	Provider         llm.Provider
	Model            string
	SubagentProvider llm.Provider
	SubagentModel    string
	AutoApprove      bool
	SessionDir       string
	CheckpointDir    string
}

type stdioRWC struct {
	io.Reader
	io.Writer
}

func (s stdioRWC) Close() error { return nil }

// ServeStdio serves ACP v1 over os.Stdin / os.Stdout until EOF or ctx cancellation.
func ServeStdio(ctx context.Context, opts Options) error {
	return ServeStream(ctx, stdioRWC{Reader: os.Stdin, Writer: os.Stdout}, opts)
}

// ServeStream serves ACP v1 over any bidirectional byte stream (including pipes in tests).
func ServeStream(ctx context.Context, rw io.ReadWriteCloser, opts Options) error {
	if opts.Version == "" {
		opts.Version = "0.6.3"
	}
	srv := &Server{
		opts:     opts,
		sessions: make(map[string]*harness.Session),
	}
	stream := jsonrpc2.NewBufferedStream(rw, acp.NDJSONObjectCodec{})
	conn := jsonrpc2.NewConn(ctx, stream, srv)
	defer conn.Close()

	select {
	case <-conn.DisconnectNotify():
		srv.closeAll()
		return nil
	case <-ctx.Done():
		srv.closeAll()
		return ctx.Err()
	}
}

// Server handles inbound Client -> Agent ACP v1 JSON-RPC methods and bridges
// Harness events back to the client via session/update notifications.
type Server struct {
	opts     Options
	mu       sync.Mutex
	sessions map[string]*harness.Session
	clientFS acp.FileSystemCapabilities
}

func (s *Server) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, sess := range s.sessions {
		sess.Close()
		delete(s.sessions, id)
	}
}

func (s *Server) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	if req.Notif {
		if req.Method == acp.MethodSessionCancel && req.Params != nil {
			var p acp.SessionCancelParams
			if json.Unmarshal(*req.Params, &p) == nil {
				s.mu.Lock()
				sess := s.sessions[p.SessionID]
				s.mu.Unlock()
				if sess != nil {
					sess.Cancel()
				}
			}
		}
		return
	}

	replyErr := func(code int64, msg string) {
		_ = conn.ReplyWithError(ctx, req.ID, &jsonrpc2.Error{Code: code, Message: msg})
	}

	switch req.Method {
	case acp.MethodInitialize:
		var p acp.InitializeParams
		if req.Params != nil {
			_ = json.Unmarshal(*req.Params, &p)
		}
		s.mu.Lock()
		if p.ClientCapabilities.FS != nil {
			s.clientFS = *p.ClientCapabilities.FS
		}
		s.mu.Unlock()
		res := acp.InitializeResult{
			ProtocolVersion: acp.ProtocolVersion,
			AgentCapabilities: acp.AgentCapabilities{
				LoadSession: true,
				PromptCapabilities: acp.PromptCapabilities{
					EmbeddedContext: true,
				},
			},
			AgentInfo: &acp.ClientInfo{
				Name:    "sunbook-native",
				Title:   "SunBook Native Agent",
				Version: s.opts.Version,
			},
		}
		_ = conn.Reply(ctx, req.ID, res)

	case acp.MethodSessionNew:
		var p acp.SessionNewParams
		if req.Params != nil {
			if err := json.Unmarshal(*req.Params, &p); err != nil {
				replyErr(jsonrpc2.CodeInvalidParams, err.Error())
				return
			}
		}
		sess, err := s.createSession(ctx, conn, p.CWD, "")
		if err != nil {
			replyErr(jsonrpc2.CodeInternalError, err.Error())
			return
		}
		sid := sess.SessionID()
		_ = conn.Reply(ctx, req.ID, acp.SessionNewResult{
			SessionID: sid,
			Modes:     harness.AvailableModes(sess.Mode()),
		})
		s.sendAvailableCommands(ctx, conn, sid)

	case acp.MethodSessionLoad:
		var p acp.SessionLoadParams
		if req.Params != nil {
			if err := json.Unmarshal(*req.Params, &p); err != nil {
				replyErr(jsonrpc2.CodeInvalidParams, err.Error())
				return
			}
		}
		sess, err := s.createSession(ctx, conn, p.CWD, p.SessionID)
		if err != nil {
			replyErr(jsonrpc2.CodeInternalError, err.Error())
			return
		}
		_ = conn.Reply(ctx, req.ID, acp.SessionLoadResult{
			Modes: harness.AvailableModes(sess.Mode()),
		})
		s.sendAvailableCommands(ctx, conn, sess.SessionID())

	case acp.MethodSessionSetMode:
		var p acp.SessionSetModeParams
		if req.Params == nil || json.Unmarshal(*req.Params, &p) != nil {
			replyErr(jsonrpc2.CodeInvalidParams, "invalid set_mode params")
			return
		}
		s.mu.Lock()
		sess := s.sessions[p.SessionID]
		s.mu.Unlock()
		if sess == nil {
			replyErr(jsonrpc2.CodeInvalidParams, "unknown sessionId")
			return
		}
		if err := sess.SetMode(p.ModeID); err != nil {
			replyErr(jsonrpc2.CodeInvalidParams, err.Error())
			return
		}
		_ = conn.Reply(ctx, req.ID, map[string]any{})

	case acp.MethodSessionPrompt:
		var p acp.SessionPromptParams
		if req.Params == nil || json.Unmarshal(*req.Params, &p) != nil {
			replyErr(jsonrpc2.CodeInvalidParams, "invalid prompt params")
			return
		}
		s.mu.Lock()
		sess := s.sessions[p.SessionID]
		s.mu.Unlock()
		if sess == nil {
			replyErr(jsonrpc2.CodeInvalidParams, "unknown sessionId")
			return
		}
		// Run prompt asynchronously so session/cancel notifications can be processed concurrently.
		go func() {
			userPrompt, extra := flattenPromptBlocks(p.Prompt)
			stopReason, err := sess.Prompt(ctx, userPrompt, extra, nil)
			if err != nil {
				replyErr(jsonrpc2.CodeInternalError, err.Error())
				return
			}
			_ = conn.Reply(ctx, req.ID, acp.SessionPromptResult{StopReason: stopReason})
		}()

	default:
		replyErr(jsonrpc2.CodeMethodNotFound, fmt.Sprintf("method %q not implemented", req.Method))
	}
}

func (s *Server) createSession(ctx context.Context, conn *jsonrpc2.Conn, cwd, sessionID string) (*harness.Session, error) {
	if strings.TrimSpace(cwd) == "" {
		cwd, _ = os.Getwd()
	}
	providerID := s.opts.ProviderID
	providerCfg := s.opts.ProviderCfg
	model := s.opts.Model
	provider := s.opts.Provider
	if provider == nil {
		if providerID == "" || model == "" {
			pid, pcfg, mod := config.ResolveActiveNativeProvider(s.opts.Config, s.opts.Secrets)
			if providerID == "" {
				providerID = pid
				providerCfg = pcfg
			}
			if model == "" {
				model = mod
			}
		}
		if providerID != "" {
			key, _ := config.ResolveProviderAPIKey(providerID, providerCfg, s.opts.Secrets)
			var err error
			provider, err = llm.NewProvider(providerID, providerCfg, key, "")
			if err != nil {
				return nil, err
			}
		}
	}
	if provider == nil {
		return nil, errors.New("no LLM provider configured for SunBook Native Agent")
	}

	host := agent.NewLocalHostEnv(cwd, false, s.opts.AutoApprove)
	var sid string
	host.PermissionFn = func(pctx context.Context, preq acp.RequestPermissionParams) (acp.RequestPermissionResult, error) {
		if s.opts.AutoApprove {
			for _, opt := range preq.Options {
				if opt.Kind == acp.PermissionAllowOnce || opt.Kind == acp.PermissionAllowAlways {
					return acp.SelectedPermissionResult(opt.OptionID), nil
				}
			}
		}
		preq.SessionID = sid
		var res acp.RequestPermissionResult
		if err := conn.Call(pctx, acp.MethodSessionRequestPermission, preq, &res); err != nil {
			return acp.CancelledPermissionResult(), err
		}
		return res, nil
	}

	sess, err := harness.NewSession(harness.Options{
		AgentName:        "SunBook Native",
		WorkspaceKey:     cwd,
		SessionID:        sessionID,
		SessionDir:       s.opts.SessionDir,
		CheckpointDir:    s.opts.CheckpointDir,
		Config:           s.opts.Config,
		ProviderID:       providerID,
		ProviderCfg:      providerCfg,
		Provider:         provider,
		Model:            model,
		SubagentProvider: s.opts.SubagentProvider,
		SubagentModel:    s.opts.SubagentModel,
		Host:             host,
		OnEvent: func(ev harness.Event) {
			s.forwardEvent(ctx, conn, sid, ev)
		},
	})
	if err != nil {
		return nil, err
	}
	sid = sess.SessionID()
	s.mu.Lock()
	s.sessions[sid] = sess
	s.mu.Unlock()
	return sess, nil
}

func (s *Server) sendAvailableCommands(ctx context.Context, conn *jsonrpc2.Conn, sessionID string) {
	raw, _ := json.Marshal(map[string]any{
		"sessionUpdate":     acp.UpdateAvailableCommandsUpdate,
		"availableCommands": harness.AvailableCommands(),
	})
	_ = conn.Notify(ctx, acp.MethodSessionUpdate, acp.SessionUpdateNotification{
		SessionID: sessionID,
		Update:    raw,
	})
}

func (s *Server) forwardEvent(ctx context.Context, conn *jsonrpc2.Conn, sessionID string, ev harness.Event) {
	if conn == nil || sessionID == "" {
		return
	}
	var payload any
	switch ev.Kind {
	case harness.EventTextDelta:
		payload = map[string]any{
			"sessionUpdate": acp.UpdateAgentMessageChunk,
			"messageId":     ev.MessageID,
			"content":       acp.ContentBlock{Type: "text", Text: ev.Text},
		}
	case harness.EventThinkingDelta:
		payload = map[string]any{
			"sessionUpdate": acp.UpdateAgentThoughtChunk,
			"messageId":     ev.MessageID,
			"content":       acp.ContentBlock{Type: "text", Text: ev.Text},
		}
	case harness.EventPlanUpdate:
		payload = map[string]any{
			"sessionUpdate": acp.UpdatePlan,
			"entries":       ev.Plan,
		}
	case harness.EventModeChanged:
		payload = map[string]any{
			"sessionUpdate": acp.UpdateCurrentModeUpdate,
			"currentModeId": ev.Mode,
		}
	case harness.EventToolStart, harness.EventToolUpdate, harness.EventToolDone:
		kind := acp.UpdateToolCallUpdate
		if ev.Kind == harness.EventToolStart {
			kind = acp.UpdateToolCall
		}
		var content []acp.ToolCallContent
		for _, d := range ev.Diffs {
			var oldPtr *string
			if d.OldExists {
				oldCopy := d.OldText
				oldPtr = &oldCopy
			}
			content = append(content, acp.ToolCallContent{
				Type:    "diff",
				Path:    d.Path,
				OldText: oldPtr,
				NewText: d.NewText,
			})
		}
		if ev.Kind == harness.EventToolDone && ev.Text != "" && len(ev.Diffs) == 0 {
			content = append(content, acp.ToolCallContent{
				Type:    "content",
				Content: &acp.ContentBlock{Type: "text", Text: ev.Text},
			})
		}
		payload = map[string]any{
			"sessionUpdate": kind,
			"toolCallId":    ev.ToolCallID,
			"title":         ev.Title,
			"kind":          ev.ToolKind,
			"status":        ev.Status,
			"locations":     ev.Locations,
			"content":       content,
		}
	default:
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_ = conn.Notify(ctx, acp.MethodSessionUpdate, acp.SessionUpdateNotification{
		SessionID: sessionID,
		Update:    raw,
	})
}

func flattenPromptBlocks(blocks []acp.ContentBlock) (userPrompt string, extra []string) {
	if len(blocks) == 0 {
		return "", nil
	}
	var texts []string
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if strings.TrimSpace(b.Text) != "" {
				texts = append(texts, b.Text)
			}
		case "resource":
			if b.Resource != nil && b.Resource.Text != "" {
				texts = append(texts, fmt.Sprintf("[Attached %s]\n%s", b.Resource.URI, b.Resource.Text))
			}
		case "resource_link":
			if b.URI != "" {
				texts = append(texts, fmt.Sprintf("[Linked resource: %s (%s)]", b.Name, b.URI))
			}
		}
	}
	if len(texts) == 0 {
		return "", nil
	}
	return texts[len(texts)-1], texts[:len(texts)-1]
}
