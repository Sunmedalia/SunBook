package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"sunbook/internal/agent"
	"sunbook/internal/config"
)

func TestSearchFilesWithholdsSensitiveFiles(t *testing.T) {
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "credentials.json"), []byte(`{"k":"SECRET_PK"}`+"\n"), 0644)
	_ = os.WriteFile(filepath.Join(root, "server.pem"), []byte("SECRET_PEM\n"), 0644)
	_ = os.WriteFile(filepath.Join(root, "main.go"), []byte("// SECRET_ok\n"), 0644)
	host := agent.NewLocalHostEnv(root, false, false)
	for _, policy := range []string{"block", "confirm", ""} {
		ec := &ExecContext{Host: host, SensitiveFilePolicy: policy}
		out := SearchFilesTool{}.Execute(context.Background(), ec, json.RawMessage(`{"query":"SECRET"}`))
		if strings.Contains(out.Text, "SECRET_PK") || strings.Contains(out.Text, "SECRET_PEM") {
			t.Fatalf("policy %q leaked sensitive content: %s", policy, out.Text)
		}
		if !strings.Contains(out.Text, "SECRET_ok") || !strings.Contains(out.Text, "withheld") {
			t.Fatalf("policy %q: expected normal hit plus withheld note, got %s", policy, out.Text)
		}
	}
	ec := &ExecContext{Host: host, SensitiveFilePolicy: "allow"}
	out := SearchFilesTool{}.Execute(context.Background(), ec, json.RawMessage(`{"query":"SECRET"}`))
	if !strings.Contains(out.Text, "SECRET_PK") {
		t.Fatalf("allow policy should return sensitive hits: %s", out.Text)
	}
}

func TestRunCommandRefusedOnReadOnlyHost(t *testing.T) {
	ec := &ExecContext{Host: agent.NewLocalHostEnv(t.TempDir(), true, true)}
	out := RunCommandTool{}.Execute(context.Background(), ec, json.RawMessage(`{"command":"echo hi"}`))
	if !out.IsError || !strings.Contains(out.Text, "read-only") {
		t.Fatalf("expected read-only refusal, got %+v", out)
	}
}

func TestReadFileCanPageScratchSpillButNotOtherOutsidePaths(t *testing.T) {
	root := t.TempDir()
	scratch := t.TempDir()
	long := strings.Repeat("line of output\n", 5000)
	_, spill := ShapeOutput(long, scratch, "cmd", 1024)
	if spill == "" {
		t.Fatal("expected spill file")
	}
	ec := &ExecContext{Host: agent.NewLocalHostEnv(root, false, false), ScratchDir: scratch}
	raw, _ := json.Marshal(map[string]any{"path": spill, "start_line": 10, "limit": 5})
	out := ReadFileTool{}.Execute(context.Background(), ec, raw)
	if out.IsError || !strings.Contains(out.Text, "line of output") {
		t.Fatalf("expected spill to be readable, got %+v", out)
	}
	outside := filepath.Join(t.TempDir(), "x.txt")
	_ = os.WriteFile(outside, []byte("nope"), 0644)
	raw, _ = json.Marshal(map[string]any{"path": outside})
	if out := (ReadFileTool{}).Execute(context.Background(), ec, raw); !out.IsError {
		t.Fatalf("paths outside workspace and scratch must stay denied: %+v", out)
	}
	raw, _ = json.Marshal(map[string]any{"path": filepath.Join(scratch, "..", filepath.Base(outside))})
	if out := (ReadFileTool{}).Execute(context.Background(), ec, raw); !out.IsError {
		t.Fatalf("scratch traversal must be denied: %+v", out)
	}
}

func TestMCPToolNameIsProviderSafe(t *testing.T) {
	valid := regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
	cases := [][2]string{
		{"github", "create_issue"},
		{"fs", "read.file"},
		{"my server", "tool/with:odd chars"},
		{"srv", strings.Repeat("very_long_tool_name_", 6)},
	}
	seen := map[string]bool{}
	for _, c := range cases {
		n := MCPToolName(c[0], c[1])
		if !valid.MatchString(n) {
			t.Fatalf("invalid tool name %q for %v", n, c)
		}
		if seen[n] {
			t.Fatalf("duplicate name %q", n)
		}
		seen[n] = true
	}
	if MCPToolName("github", "create_issue") != "mcp__github__create_issue" {
		t.Fatal("clean names should stay readable")
	}
	if MCPToolName("a", "b.c") == MCPToolName("a", "b_c") {
		t.Fatal("rewritten names must not collide with clean ones")
	}
}

// TestHelperMCPServer is a tiny stdio MCP server used by the MCP client tests.
func TestHelperMCPServer(t *testing.T) {
	if os.Getenv("SUNBOOK_TEST_MCP_HELPER") != "1" {
		return
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<20)
	initialized := false
	for in.Scan() {
		var req struct {
			ID     *int64          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &req) != nil {
			continue
		}
		if req.Method == "notifications/initialized" {
			initialized = true
			continue
		}
		if req.ID == nil {
			continue
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": mcpProtocolVersion, "capabilities": map[string]any{}}
		case "tools/list":
			if !initialized {
				_, _ = os.Stdout.WriteString(`{"jsonrpc":"2.0","id":` + itoa(*req.ID) + `,"error":{"code":-32600,"message":"not initialized"}}` + "\n")
				continue
			}
			result = map[string]any{"tools": []any{map[string]any{"name": "echo"}, map[string]any{"name": "slow"}}}
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if p.Name == "slow" {
				time.Sleep(700 * time.Millisecond)
			}
			// Interleave a server notification to make sure it's ignored.
			_, _ = os.Stdout.WriteString(`{"jsonrpc":"2.0","method":"notifications/message","params":{}}` + "\n")
			text, _ := p.Arguments["text"].(string)
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": p.Name + ":" + text}}}
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": *req.ID, "result": result})
		_, _ = os.Stdout.Write(append(b, '\n'))
	}
	os.Exit(0)
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestMCPStdioClientRecoversAfterTimeout(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	cfg := config.MCPServerConfig{
		Command: exe,
		Args:    []string{"-test.run=^TestHelperMCPServer$"},
		Env:     map[string]string{"SUNBOOK_TEST_MCP_HELPER": "1"},
	}
	ctx := context.Background()
	c, err := ConnectMCP(ctx, "helper", cfg)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer c.Close()
	tools, err := c.ListTools(ctx)
	if err != nil || len(tools) != 2 {
		t.Fatalf("tools/list (requires initialized notification): %v %v", tools, err)
	}
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	_, _, err = c.CallTool(short, "slow", json.RawMessage(`{"text":"a"}`))
	cancel()
	if err == nil {
		t.Fatal("expected timeout on slow call")
	}
	// The late reply to "slow" must not be delivered to (or swallow) the next call.
	for i := 0; i < 3; i++ {
		text, isErr, err := c.CallTool(ctx, "echo", json.RawMessage(`{"text":"b"}`))
		if err != nil || isErr || text != "echo:b" {
			t.Fatalf("call %d after timeout: text=%q isErr=%v err=%v", i, text, isErr, err)
		}
	}
}
