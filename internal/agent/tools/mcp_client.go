package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"sunbook/internal/acp"
	"sunbook/internal/agent"
	"sunbook/internal/config"
)

const maxMCPStderrBytes = 32 * 1024

// MCPServerInfo identifies a connected MCP server from its initialize result.
type MCPServerInfo struct {
	Name    string
	Version string
}

// MCPServerCapabilities captures feature groups advertised during initialize.
type MCPServerCapabilities struct {
	Tools     bool
	Resources bool
	Prompts   bool
}

// MCPToolDescriptor represents one tool discovered from an MCP server.
type MCPToolDescriptor struct {
	ServerID        string
	Name            string
	Title           string
	Description     string
	InputSchema     json.RawMessage
	ReadOnlyHint    bool
	DestructiveHint bool
}

// MCPResourceDescriptor represents one readable resource advertised by an MCP server.
type MCPResourceDescriptor struct {
	ServerID    string
	URI         string
	Name        string
	Description string
	MimeType    string
}

// MCPPromptArgument describes one parameter of an MCP prompt template.
type MCPPromptArgument struct {
	Name        string
	Description string
	Required    bool
}

// MCPPromptDescriptor represents one prompt template advertised by an MCP server.
type MCPPromptDescriptor struct {
	ServerID    string
	Name        string
	Description string
	Arguments   []MCPPromptArgument
}

// ConnectMCPOptions supplies security and secret overrides when connecting an MCP server.
type ConnectMCPOptions struct {
	Secrets        map[string]string // from 0600 .agent-secrets.json mcpSecrets[serverID]
	SecretEnvNames []string          // LLM provider API key env names to scrub from stdio children
	HTTPTransport  http.RoundTripper // optional transport override (used in tests)
}

// MCPClient connects to one external MCP server over stdio or HTTP JSON-RPC 2.0.
type MCPClient struct {
	id           string
	cfg          config.MCPServerConfig
	secrets      map[string]string
	transport    string
	httpClient   *http.Client
	cmd          *exec.Cmd
	procJob      io.Closer
	stdin        io.WriteCloser
	stdout       *bufio.Reader
	writeMu      sync.Mutex
	reqSeq       atomic.Int64
	closed       atomic.Bool
	serverInfo   MCPServerInfo
	capabilities MCPServerCapabilities

	// stdio: one long-lived reader goroutine routes responses by JSON-RPC id.
	pendingMu sync.Mutex
	pending   map[int64]chan json.RawMessage
	readErr   error

	// stdio bounded stderr ring buffer for UI diagnostics.
	stderrMu  sync.Mutex
	stderrBuf bytes.Buffer

	// Streamable HTTP session affinity (Mcp-Session-Id).
	sessionMu sync.Mutex
	sessionID string
}

const mcpProtocolVersion = "2025-06-18"

// ConnectMCP initializes a lightweight MCP client for serverID (stdio or HTTP).
func ConnectMCP(ctx context.Context, serverID string, cfg config.MCPServerConfig) (*MCPClient, error) {
	return ConnectMCPWithOptions(ctx, serverID, cfg, ConnectMCPOptions{})
}

// ConnectMCPWithOptions initializes an MCP client with secret interpolation and env scrubbing.
func ConnectMCPWithOptions(ctx context.Context, serverID string, cfg config.MCPServerConfig, opts ConnectMCPOptions) (*MCPClient, error) {
	if cfg.Disabled {
		return nil, errors.New("mcp server is disabled")
	}
	tr := cfg.EffectiveTransport()
	c := &MCPClient{
		id:        serverID,
		cfg:       cfg,
		secrets:   opts.Secrets,
		transport: tr,
		httpClient: &http.Client{
			Timeout:   time.Duration(cfg.EffectiveTimeoutSec()) * time.Second,
			Transport: opts.HTTPTransport,
		},
		pending: make(map[int64]chan json.RawMessage),
	}
	if tr == "stdio" {
		if strings.TrimSpace(cfg.Command) == "" {
			return nil, fmt.Errorf("mcp server %s: command is required", serverID)
		}
		cmd := exec.Command(cfg.Command, cfg.Args...)
		agent.ConfigureBackgroundCmd(cmd)
		// Scrub LLM provider API key variables from stdio MCP subprocesses,
		// then merge explicit cfg.Env (with ${env:VAR}/${secret:KEY} expansion) and secrets.
		baseEnv := agent.SanitizedCommandEnv(opts.SecretEnvNames...)
		envMap := make(map[string]string, len(baseEnv)+len(cfg.Env)+len(opts.Secrets))
		envOrder := make([]string, 0, len(baseEnv)+len(cfg.Env)+len(opts.Secrets))
		setEnv := func(k, v string) {
			if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) {
				return
			}
			if _, exists := envMap[k]; !exists {
				envOrder = append(envOrder, k)
			}
			envMap[k] = v
		}
		for _, kv := range baseEnv {
			if k, v, ok := strings.Cut(kv, "="); ok {
				setEnv(k, v)
			}
		}
		for k, v := range opts.Secrets {
			// Skip HTTP-style header names when injecting default env secrets.
			if strings.ContainsRune(k, '-') || strings.EqualFold(k, "authorization") {
				continue
			}
			setEnv(k, v)
		}
		for k, v := range cfg.Env {
			setEnv(k, expandMCPSecretValue(v, opts.Secrets))
		}
		envList := make([]string, 0, len(envOrder))
		for _, k := range envOrder {
			envList = append(envList, k+"="+envMap[k])
		}
		cmd.Env = envList

		in, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			_ = in.Close()
			return nil, err
		}
		errPipe, err := cmd.StderrPipe()
		if err != nil {
			_ = in.Close()
			_ = out.Close()
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			_ = in.Close()
			_ = out.Close()
			_ = errPipe.Close()
			return nil, fmt.Errorf("start mcp server %s: %w", serverID, err)
		}
		c.cmd = cmd
		c.procJob = agent.AttachProcessJob(cmd)
		c.stdin = in
		c.stdout = bufio.NewReaderSize(out, 64*1024)
		go c.readLoop()
		go c.readStderrLoop(errPipe)
	}

	initCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.EffectiveTimeoutSec())*time.Second)
	defer cancel()
	initRaw, err := c.call(initCtx, "initialize", map[string]any{
		"protocolVersion": mcpProtocolVersion,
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
	c.parseInitializeResult(initRaw)
	// The spec requires the client to confirm initialization before any other
	// request; several SDKs reject tools/list otherwise.
	if err := c.notify(initCtx, "notifications/initialized", map[string]any{}); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("mcp %s initialized notification: %w", serverID, err)
	}
	return c, nil
}

func (c *MCPClient) parseInitializeResult(raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var res struct {
		ServerInfo struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
		Capabilities struct {
			Tools     json.RawMessage `json:"tools"`
			Resources json.RawMessage `json:"resources"`
			Prompts   json.RawMessage `json:"prompts"`
		} `json:"capabilities"`
	}
	if json.Unmarshal(raw, &res) != nil {
		return
	}
	c.serverInfo = MCPServerInfo{
		Name:    strings.TrimSpace(res.ServerInfo.Name),
		Version: strings.TrimSpace(res.ServerInfo.Version),
	}
	hasCap := func(r json.RawMessage) bool {
		t := bytes.TrimSpace(r)
		return len(t) > 0 && !bytes.Equal(t, []byte("null")) && !bytes.Equal(t, []byte("false"))
	}
	c.capabilities = MCPServerCapabilities{
		Tools:     hasCap(res.Capabilities.Tools),
		Resources: hasCap(res.Capabilities.Resources),
		Prompts:   hasCap(res.Capabilities.Prompts),
	}
}

func (c *MCPClient) ServerInfo() MCPServerInfo { return c.serverInfo }
func (c *MCPClient) Capabilities() MCPServerCapabilities {
	return c.capabilities
}

func (c *MCPClient) RecentStderr() string {
	c.stderrMu.Lock()
	defer c.stderrMu.Unlock()
	return strings.TrimSpace(c.stderrBuf.String())
}

func (c *MCPClient) readStderrLoop(r io.ReadCloser) {
	defer r.Close()
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			c.stderrMu.Lock()
			if c.stderrBuf.Len()+n > maxMCPStderrBytes {
				combined := append(c.stderrBuf.Bytes(), buf[:n]...)
				if len(combined) > maxMCPStderrBytes {
					combined = combined[len(combined)-maxMCPStderrBytes:]
				}
				c.stderrBuf.Reset()
				c.stderrBuf.Write(combined)
			} else {
				c.stderrBuf.Write(buf[:n])
			}
			c.stderrMu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func expandMCPSecretValue(raw string, secrets map[string]string) string {
	if !strings.Contains(raw, "${") {
		return raw
	}
	var out strings.Builder
	for i := 0; i < len(raw); {
		idx := strings.Index(raw[i:], "${")
		if idx < 0 {
			out.WriteString(raw[i:])
			break
		}
		out.WriteString(raw[i : i+idx])
		end := strings.IndexByte(raw[i+idx+2:], '}')
		if end < 0 {
			out.WriteString(raw[i+idx:])
			break
		}
		token := raw[i+idx+2 : i+idx+2+end]
		if key, ok := strings.CutPrefix(token, "secret:"); ok {
			out.WriteString(secrets[strings.TrimSpace(key)])
		} else if key, ok := strings.CutPrefix(token, "env:"); ok {
			out.WriteString(os.Getenv(strings.TrimSpace(key)))
		} else if v, ok := secrets[token]; ok {
			out.WriteString(v)
		} else {
			out.WriteString(os.Getenv(token))
		}
		i = i + idx + 2 + end + 1
	}
	return out.String()
}

func (c *MCPClient) ListTools(ctx context.Context) ([]MCPToolDescriptor, error) {
	var out []MCPToolDescriptor
	cursor := ""
	for page := 0; page < 20; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := c.callWithTimeout(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var res struct {
			Tools []struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				InputSchema json.RawMessage `json:"inputSchema"`
				Annotations *struct {
					Title           string `json:"title"`
					ReadOnlyHint    bool   `json:"readOnlyHint"`
					DestructiveHint *bool  `json:"destructiveHint"`
				} `json:"annotations"`
			} `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, err
		}
		for _, t := range res.Tools {
			desc := MCPToolDescriptor{
				ServerID:    c.id,
				Name:        t.Name,
				Description: t.Description,
				InputSchema: t.InputSchema,
			}
			if t.Annotations != nil {
				desc.Title = t.Annotations.Title
				desc.ReadOnlyHint = t.Annotations.ReadOnlyHint
				if t.Annotations.DestructiveHint != nil {
					desc.DestructiveHint = *t.Annotations.DestructiveHint
				}
			}
			out = append(out, desc)
		}
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	return out, nil
}

// ListResources queries resources/list across pages.
func (c *MCPClient) ListResources(ctx context.Context) ([]MCPResourceDescriptor, error) {
	var out []MCPResourceDescriptor
	cursor := ""
	for page := 0; page < 20; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := c.callWithTimeout(ctx, "resources/list", params)
		if err != nil {
			return nil, err
		}
		var res struct {
			Resources []struct {
				URI         string `json:"uri"`
				Name        string `json:"name"`
				Description string `json:"description"`
				MimeType    string `json:"mimeType"`
			} `json:"resources"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, err
		}
		for _, r := range res.Resources {
			if strings.TrimSpace(r.URI) == "" {
				continue
			}
			out = append(out, MCPResourceDescriptor{
				ServerID:    c.id,
				URI:         r.URI,
				Name:        r.Name,
				Description: r.Description,
				MimeType:    r.MimeType,
			})
		}
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	return out, nil
}

// ReadResource invokes resources/read and returns concatenated text content and MIME type.
func (c *MCPClient) ReadResource(ctx context.Context, uri string) (string, string, error) {
	raw, err := c.callWithTimeout(ctx, "resources/read", map[string]any{"uri": uri})
	if err != nil {
		return "", "", err
	}
	var res struct {
		Contents []struct {
			URI      string `json:"uri"`
			MimeType string `json:"mimeType"`
			Text     string `json:"text"`
			Blob     string `json:"blob"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return string(raw), "application/json", nil
	}
	var parts []string
	mime := ""
	for _, item := range res.Contents {
		if mime == "" && item.MimeType != "" {
			mime = item.MimeType
		}
		if item.Text != "" {
			parts = append(parts, item.Text)
		} else if item.Blob != "" {
			parts = append(parts, fmt.Sprintf("[binary resource %s (%s, %d base64 chars)]", item.URI, item.MimeType, len(item.Blob)))
		}
	}
	return strings.Join(parts, "\n"), mime, nil
}

// ListPrompts queries prompts/list across pages.
func (c *MCPClient) ListPrompts(ctx context.Context) ([]MCPPromptDescriptor, error) {
	var out []MCPPromptDescriptor
	cursor := ""
	for page := 0; page < 20; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := c.callWithTimeout(ctx, "prompts/list", params)
		if err != nil {
			return nil, err
		}
		var res struct {
			Prompts []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Arguments   []struct {
					Name        string `json:"name"`
					Description string `json:"description"`
					Required    bool   `json:"required"`
				} `json:"arguments"`
			} `json:"prompts"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, err
		}
		for _, p := range res.Prompts {
			if strings.TrimSpace(p.Name) == "" {
				continue
			}
			args := make([]MCPPromptArgument, 0, len(p.Arguments))
			for _, a := range p.Arguments {
				args = append(args, MCPPromptArgument{
					Name:        a.Name,
					Description: a.Description,
					Required:    a.Required,
				})
			}
			out = append(out, MCPPromptDescriptor{
				ServerID:    c.id,
				Name:        p.Name,
				Description: p.Description,
				Arguments:   args,
			})
		}
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	return out, nil
}

// GetPrompt invokes prompts/get and flattens returned messages into a prompt string.
func (c *MCPClient) GetPrompt(ctx context.Context, name string, args map[string]string) (string, error) {
	params := map[string]any{"name": name}
	if len(args) > 0 {
		params["arguments"] = args
	}
	raw, err := c.callWithTimeout(ctx, "prompts/get", params)
	if err != nil {
		return "", err
	}
	var res struct {
		Description string `json:"description"`
		Messages    []struct {
			Role    string `json:"role"`
			Content struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				Resource *struct {
					URI  string `json:"uri"`
					Text string `json:"text"`
				} `json:"resource"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return string(raw), nil
	}
	var parts []string
	for _, m := range res.Messages {
		if m.Content.Text != "" {
			parts = append(parts, m.Content.Text)
		} else if m.Content.Resource != nil && m.Content.Resource.Text != "" {
			parts = append(parts, fmt.Sprintf("[Resource %s]\n%s", m.Content.Resource.URI, m.Content.Resource.Text))
		}
	}
	return strings.Join(parts, "\n\n"), nil
}

func (c *MCPClient) CallTool(ctx context.Context, name string, args json.RawMessage) (string, bool, error) {
	var parsedArgs any = map[string]any{}
	if len(bytes.TrimSpace(args)) > 0 {
		_ = json.Unmarshal(args, &parsedArgs)
	}
	raw, err := c.callWithTimeout(ctx, "tools/call", map[string]any{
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
		} else if item.Type != "" && item.Type != "text" {
			parts = append(parts, fmt.Sprintf("[%s content omitted]", item.Type))
		}
	}
	return strings.Join(parts, "\n"), res.IsError, nil
}

func (c *MCPClient) Close() error {
	if !c.closed.CompareAndSwap(false, true) {
		return nil
	}
	c.writeMu.Lock()
	if c.stdin != nil {
		_ = c.stdin.Close()
	}
	c.writeMu.Unlock()
	if c.procJob != nil {
		_ = c.procJob.Close()
	}
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
		_ = c.cmd.Wait()
	}
	if c.transport == "http" {
		c.sessionMu.Lock()
		sid := c.sessionID
		c.sessionMu.Unlock()
		if sid != "" && strings.TrimSpace(c.cfg.URL) != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.cfg.URL, nil); err == nil {
				c.applyHTTPHeaders(req)
				if resp, err := c.httpClient.Do(req); err == nil {
					_ = resp.Body.Close()
				}
			}
			cancel()
		}
	}
	return nil
}

func (c *MCPClient) callWithTimeout(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(c.cfg.EffectiveTimeoutSec())*time.Second)
		defer cancel()
	}
	return c.call(ctx, method, params)
}

// readLoop is the only reader of the stdio pipe; it delivers each response to
// the waiter registered for its id and drops notifications / stale responses
// (e.g. replies to requests whose caller already timed out).
func (c *MCPClient) readLoop() {
	for {
		line, err := c.stdout.ReadBytes('\n')
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			var env struct {
				ID     *json.RawMessage `json:"id"`
				Method string           `json:"method"`
			}
			if json.Unmarshal(trimmed, &env) == nil && env.ID != nil && env.Method == "" {
				var id int64
				if json.Unmarshal(*env.ID, &id) == nil {
					c.pendingMu.Lock()
					ch := c.pending[id]
					delete(c.pending, id)
					c.pendingMu.Unlock()
					if ch != nil {
						ch <- append(json.RawMessage(nil), trimmed...)
					}
				}
			}
		}
		if err != nil {
			c.pendingMu.Lock()
			c.readErr = err
			for id, ch := range c.pending {
				close(ch)
				delete(c.pending, id)
			}
			c.pendingMu.Unlock()
			return
		}
	}
}

func (c *MCPClient) notify(ctx context.Context, method string, params any) error {
	encoded, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	if err != nil {
		return err
	}
	if c.transport == "http" {
		resp, err := c.postHTTP(ctx, encoded)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("mcp http status %d", resp.StatusCode)
		}
		return nil
	}
	return c.writeLine(encoded)
}

func (c *MCPClient) writeLine(encoded []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed.Load() || c.stdin == nil {
		return errors.New("mcp stdio connection closed")
	}
	_, err := c.stdin.Write(append(encoded, '\n'))
	return err
}

func (c *MCPClient) applyHTTPHeaders(req *http.Request) {
	// Apply stored 0600 MCP secrets as headers first (e.g. Authorization),
	// then explicit config headers (supporting ${secret:KEY} / ${env:VAR}).
	for k, v := range c.secrets {
		if k != "" && v != "" && !strings.ContainsAny(k, "\r\n\x00:") && !strings.ContainsAny(v, "\r\n\x00") {
			req.Header.Set(k, v)
		}
	}
	for k, v := range c.cfg.Headers {
		req.Header.Set(k, expandMCPSecretValue(v, c.secrets))
	}
	c.sessionMu.Lock()
	if c.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", c.sessionID)
	}
	c.sessionMu.Unlock()
	req.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
}

func (c *MCPClient) postHTTP(ctx context.Context, body []byte) (*http.Response, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")
	c.applyHTTPHeaders(httpReq)
	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
		c.sessionMu.Lock()
		c.sessionID = sid
		c.sessionMu.Unlock()
	}
	return resp, nil
}

func (c *MCPClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.reqSeq.Add(1)
	encoded, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return nil, err
	}

	if c.transport == "http" {
		resp, err := c.postHTTP(ctx, encoded)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		limited := io.LimitReader(resp.Body, 8*1024*1024)
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			body, _ := io.ReadAll(io.LimitReader(limited, 4096))
			return nil, fmt.Errorf("mcp http status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		if strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
			msg, err := readSSEResponse(limited, id)
			if err != nil {
				return nil, err
			}
			return unwrapJSONRPCResult(msg)
		}
		body, err := io.ReadAll(limited)
		if err != nil {
			return nil, err
		}
		return unwrapJSONRPCResult(body)
	}

	ch := make(chan json.RawMessage, 1)
	c.pendingMu.Lock()
	if c.readErr != nil {
		rerr := c.readErr
		c.pendingMu.Unlock()
		return nil, fmt.Errorf("mcp stdio connection closed: %w", rerr)
	}
	c.pending[id] = ch
	c.pendingMu.Unlock()
	cleanup := func() {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
	}
	if err := c.writeLine(encoded); err != nil {
		cleanup()
		return nil, err
	}
	select {
	case <-ctx.Done():
		cleanup()
		// Best-effort cancellation so the server can stop work for this request.
		if b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": id, "reason": ctx.Err().Error()}}); err == nil {
			_ = c.writeLine(b)
		}
		return nil, ctx.Err()
	case line, ok := <-ch:
		if !ok {
			return nil, errors.New("mcp stdio connection closed")
		}
		return unwrapJSONRPCResult(line)
	}
}

// readSSEResponse scans a Streamable HTTP SSE body for the JSON-RPC response
// matching id, ignoring interleaved server notifications/requests.
func readSSEResponse(r io.Reader, id int64) ([]byte, error) {
	br := bufio.NewReaderSize(r, 64*1024)
	var data bytes.Buffer
	flush := func() []byte {
		defer data.Reset()
		payload := bytes.TrimSpace(data.Bytes())
		if len(payload) == 0 {
			return nil
		}
		var env struct {
			ID     *int64 `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal(payload, &env) == nil && env.ID != nil && *env.ID == id && env.Method == "" {
			return append([]byte(nil), payload...)
		}
		return nil
	}
	for {
		line, err := br.ReadBytes('\n')
		trimmed := bytes.TrimRight(line, "\r\n")
		if len(trimmed) == 0 && len(line) > 0 {
			if msg := flush(); msg != nil {
				return msg, nil
			}
		} else if rest, ok := bytes.CutPrefix(trimmed, []byte("data:")); ok {
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.Write(bytes.TrimPrefix(rest, []byte(" ")))
		}
		if err != nil {
			if msg := flush(); msg != nil {
				return msg, nil
			}
			if errors.Is(err, io.EOF) {
				return nil, errors.New("mcp http stream ended without a response")
			}
			return nil, err
		}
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
	return MCPToolName(a.Desc.ServerID, a.Desc.Name)
}

// MCPToolName builds a provider-safe tool name (^[a-zA-Z0-9_-]{1,64}$, as
// required by Anthropic/OpenAI/Gemini) from an MCP server id and tool name.
// Over-long or rewritten names get a short hash suffix to stay unique.
func MCPToolName(serverID, tool string) string {
	clean := func(s string) string {
		var b strings.Builder
		for _, r := range s {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
				b.WriteRune(r)
			} else {
				b.WriteByte('_')
			}
		}
		return b.String()
	}
	name := "mcp__" + clean(serverID) + "__" + clean(tool)
	if len(name) <= 64 && name == "mcp__"+serverID+"__"+tool {
		return name
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(serverID + "\x00" + tool))
	suffix := fmt.Sprintf("_%08x", h.Sum32())
	if len(name)+len(suffix) > 64 {
		name = name[:64-len(suffix)]
	}
	return name + suffix
}
func (a MCPToolAdapter) Kind() string {
	if a.Desc.ReadOnlyHint {
		return "read"
	}
	if a.Desc.DestructiveHint {
		return "delete"
	}
	return "other"
}
func (a MCPToolAdapter) ReadOnly() bool { return a.Desc.ReadOnlyHint }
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
			Kind:       a.Kind(),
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
		Metadata: map[string]any{
			"mcpServer": a.Desc.ServerID,
			"mcpTool":   a.Desc.Name,
		},
	}
}
