package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"sunbook/internal/acp"
	"sunbook/internal/config"
)

// MCPToolDescriptor represents one tool discovered from an MCP server.
type MCPToolDescriptor struct {
	ServerID    string
	Name        string
	Description string
	InputSchema json.RawMessage
}

// MCPClient connects to one external MCP server over stdio or HTTP JSON-RPC 2.0.
type MCPClient struct {
	id         string
	cfg        config.MCPServerConfig
	transport  string
	httpClient *http.Client
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	stdout     *bufio.Reader
	mu         sync.Mutex
	reqSeq     atomic.Int64
	closed     atomic.Bool
}

// ConnectMCP initializes a lightweight MCP client for serverID (stdio or HTTP).
func ConnectMCP(ctx context.Context, serverID string, cfg config.MCPServerConfig) (*MCPClient, error) {
	if cfg.Disabled {
		return nil, errors.New("mcp server is disabled")
	}
	tr := cfg.EffectiveTransport()
	c := &MCPClient{
		id:        serverID,
		cfg:       cfg,
		transport: tr,
		httpClient: &http.Client{
			Timeout: time.Duration(cfg.EffectiveTimeoutSec()) * time.Second,
		},
	}
	if tr == "stdio" {
		if strings.TrimSpace(cfg.Command) == "" {
			return nil, fmt.Errorf("mcp server %s: command is required", serverID)
		}
		cmd := exec.Command(cfg.Command, cfg.Args...)
		if len(cfg.Env) > 0 {
			env := append([]string(nil), os.Environ()...)
			for k, v := range cfg.Env {
				env = append(env, k+"="+v)
			}
			cmd.Env = env
		}
		in, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			_ = in.Close()
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			_ = in.Close()
			_ = out.Close()
			return nil, fmt.Errorf("start mcp server %s: %w", serverID, err)
		}
		c.cmd = cmd
		c.stdin = in
		c.stdout = bufio.NewReaderSize(out, 64*1024)
	}

	initCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.EffectiveTimeoutSec())*time.Second)
	defer cancel()
	_, err := c.call(initCtx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "sunbook-native-agent",
			"version": "1.0.0",
		},
	})
	if err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("mcp %s initialize: %w", serverID, err)
	}
	return c, nil
}

func (c *MCPClient) ListTools(ctx context.Context) ([]MCPToolDescriptor, error) {
	raw, err := c.call(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var res struct {
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	out := make([]MCPToolDescriptor, 0, len(res.Tools))
	for _, t := range res.Tools {
		out = append(out, MCPToolDescriptor{
			ServerID:    c.id,
			Name:        t.Name,
			Description: t.Description,
			InputSchema: t.InputSchema,
		})
	}
	return out, nil
}

func (c *MCPClient) CallTool(ctx context.Context, name string, args json.RawMessage) (string, bool, error) {
	var parsedArgs any = map[string]any{}
	if len(bytes.TrimSpace(args)) > 0 {
		_ = json.Unmarshal(args, &parsedArgs)
	}
	raw, err := c.call(ctx, "tools/call", map[string]any{
		"name":      name,
		"arguments": parsedArgs,
	})
	if err != nil {
		return "", true, err
	}
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return string(raw), false, nil
	}
	var parts []string
	for _, item := range res.Content {
		if item.Text != "" {
			parts = append(parts, item.Text)
		}
	}
	return strings.Join(parts, "\n"), res.IsError, nil
}

func (c *MCPClient) Close() error {
	if !c.closed.CompareAndSwap(false, true) {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stdin != nil {
		_ = c.stdin.Close()
	}
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
		_ = c.cmd.Wait()
	}
	return nil
}

func (c *MCPClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.reqSeq.Add(1)
	reqObj := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}
	encoded, err := json.Marshal(reqObj)
	if err != nil {
		return nil, err
	}

	if c.transport == "http" {
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL, bytes.NewReader(encoded))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "application/json")
		for k, v := range c.cfg.Headers {
			httpReq.Header.Set(k, v)
		}
		resp, err := c.httpClient.Do(httpReq)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
		if err != nil {
			return nil, err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("mcp http status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		return unwrapJSONRPCResult(body)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed.Load() || c.stdin == nil || c.stdout == nil {
		return nil, errors.New("mcp stdio connection closed")
	}
	if _, err := c.stdin.Write(append(encoded, '\n')); err != nil {
		return nil, err
	}
	type readRes struct {
		line []byte
		err  error
	}
	ch := make(chan readRes, 1)
	go func() {
		for {
			line, rerr := c.stdout.ReadBytes('\n')
			if rerr != nil {
				ch <- readRes{err: rerr}
				return
			}
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				continue
			}
			// Skip server-initiated notifications without an id matching our request.
			var env struct {
				ID *int64 `json:"id"`
			}
			if json.Unmarshal(trimmed, &env) == nil && env.ID != nil && *env.ID == id {
				ch <- readRes{line: trimmed}
				return
			}
		}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case rr := <-ch:
		if rr.err != nil {
			return nil, rr.err
		}
		return unwrapJSONRPCResult(rr.line)
	}
}

func unwrapJSONRPCResult(raw []byte) (json.RawMessage, error) {
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	if env.Error != nil {
		return nil, fmt.Errorf("mcp error %d: %s", env.Error.Code, env.Error.Message)
	}
	return env.Result, nil
}

// MCPToolAdapter wraps one remote MCP tool as a standard SunBook Harness Tool.
type MCPToolAdapter struct {
	Client *MCPClient
	Desc   MCPToolDescriptor
}

func (a MCPToolAdapter) Name() string {
	return "mcp__" + sanitizeTag(a.Desc.ServerID) + "__" + a.Desc.Name
}
func (a MCPToolAdapter) Kind() string   { return "other" }
func (a MCPToolAdapter) ReadOnly() bool { return false }
func (a MCPToolAdapter) Description() string {
	return fmt.Sprintf("[MCP:%s] %s", a.Desc.ServerID, a.Desc.Description)
}
func (a MCPToolAdapter) Schema() json.RawMessage {
	if len(bytes.TrimSpace(a.Desc.InputSchema)) == 0 {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return a.Desc.InputSchema
}

func (a MCPToolAdapter) Execute(ctx context.Context, ec *ExecContext, raw json.RawMessage) ToolOutput {
	perm, perr := ec.Host.RequestPermission(ctx, acp.RequestPermissionParams{
		ToolCall: acp.ToolCallSummary{
			ToolCallID: "mcp-" + sanitizeTag(a.Name()),
			Title:      fmt.Sprintf("MCP %s/%s", a.Desc.ServerID, a.Desc.Name),
			Kind:       "other",
			RawInput:   raw,
		},
		Options: []acp.PermissionOption{
			{OptionID: "allow_once", Name: "Allow once", Kind: acp.PermissionAllowOnce},
			{OptionID: "allow_always", Name: "Allow always (this MCP tool)", Kind: acp.PermissionAllowAlways},
			{OptionID: "reject_once", Name: "Reject", Kind: acp.PermissionRejectOnce},
		},
	})
	if perr != nil || perm.Outcome.Outcome != acp.OutcomeSelected || strings.HasPrefix(perm.Outcome.OptionID, "reject") {
		return ToolOutput{IsError: true, Title: a.Name(), Text: "MCP tool call rejected by user."}
	}
	text, isErr, err := a.Client.CallTool(ctx, a.Desc.Name, raw)
	if err != nil {
		return ToolOutput{IsError: true, Title: a.Name(), Text: fmt.Sprintf("MCP call failed: %v", err)}
	}
	shaped, spill := ShapeOutput(text, ec.ScratchDir, a.Name(), 16*1024)
	return ToolOutput{
		IsError:   isErr,
		Title:     fmt.Sprintf("MCP %s/%s", a.Desc.ServerID, a.Desc.Name),
		Text:      shaped,
		SpillPath: spill,
	}
}
