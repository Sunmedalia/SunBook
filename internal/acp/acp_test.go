package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
)

type pipeConn struct {
	r io.ReadCloser
	w io.WriteCloser
}

func (p *pipeConn) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *pipeConn) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *pipeConn) Close() error {
	_ = p.w.Close()
	return p.r.Close()
}

func newPipePair() (*pipeConn, *pipeConn) {
	r1, w1 := io.Pipe()
	r2, w2 := io.Pipe()
	return &pipeConn{r: r1, w: w2}, &pipeConn{r: r2, w: w1}
}

func TestNDJSONCodec(t *testing.T) {
	codec := NDJSONObjectCodec{MaxBytes: 128}
	var buf bytes.Buffer
	in := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "text": "line1\nline2"}
	if err := codec.WriteObject(&buf, in); err != nil {
		t.Fatalf("WriteObject failed: %v", err)
	}
	if strings.Count(buf.String(), "\n") != 1 {
		t.Fatalf("expected single NDJSON line, got %q", buf.String())
	}

	// Prepend blank lines to verify ReadObject skips them cleanly.
	reader := bufio.NewReader(strings.NewReader("\n\n" + buf.String()))
	var out map[string]any
	if err := codec.ReadObject(reader, &out); err != nil {
		t.Fatalf("ReadObject failed: %v", err)
	}
	if out["text"] != "line1\nline2" {
		t.Fatalf("unexpected decoded text: %#v", out["text"])
	}

	// Reject invalid UTF-8.
	badUTF8 := bufio.NewReader(bytes.NewReader([]byte{0xff, 0xfe, '\n'}))
	if err := codec.ReadObject(badUTF8, &out); !errors.Is(err, ErrInvalidUTF8) {
		t.Fatalf("expected ErrInvalidUTF8, got %v", err)
	}

	// Reject oversized frames.
	oversized := bufio.NewReader(strings.NewReader(strings.Repeat("a", 200) + "\n"))
	if err := codec.ReadObject(oversized, &out); !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("expected ErrMessageTooLarge, got %v", err)
	}
}

func TestPathGuardSecurity(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "ok.go"), []byte("package sub\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// Symlink inside workspace pointing outside workspace.
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}

	guard := PathGuard{Root: root}
	ctx := context.Background()

	// Valid existing file.
	got, err := guard.ResolveRead(ctx, root, "sub/ok.go")
	if err != nil {
		t.Fatalf("expected valid read, got %v", err)
	}
	if !strings.HasSuffix(got, filepath.Join("sub", "ok.go")) {
		t.Fatalf("unexpected resolved path %q", got)
	}

	// Valid not-yet-existing nested file inside workspace.
	if _, err := guard.ResolveWrite(ctx, root, "sub/newdir/new.go"); err != nil {
		t.Fatalf("expected valid nested write, got %v", err)
	}

	// Traversal outside workspace.
	if _, err := guard.ResolveRead(ctx, root, "../outside.txt"); !errors.Is(err, ErrPathOutsideWorkspace) {
		t.Fatalf("expected ErrPathOutsideWorkspace for traversal, got %v", err)
	}

	// Symlink escape on read & write (including non-existent child inside symlinked dir).
	if _, err := guard.ResolveRead(ctx, root, "escape/secret.txt"); !errors.Is(err, ErrPathOutsideWorkspace) {
		t.Fatalf("expected ErrPathOutsideWorkspace for symlink read, got %v", err)
	}
	if _, err := guard.ResolveWrite(ctx, root, "escape/newfile.txt"); !errors.Is(err, ErrPathOutsideWorkspace) {
		t.Fatalf("expected ErrPathOutsideWorkspace for symlink write, got %v", err)
	}

	// Protected .git internal writes blocked (including case-insensitive .GIT).
	if _, err := guard.ResolveWrite(ctx, root, ".git/hooks/pre-commit"); !errors.Is(err, ErrProtectedPath) {
		t.Fatalf("expected ErrProtectedPath for .git hook write, got %v", err)
	}
	if _, err := guard.ResolveWrite(ctx, root, ".GIT/hooks/pre-commit"); !errors.Is(err, ErrProtectedPath) {
		t.Fatalf("expected ErrProtectedPath for .GIT hook write, got %v", err)
	}
	if _, err := guard.ResolveWrite(ctx, root, ".git/config"); !errors.Is(err, ErrProtectedPath) {
		t.Fatalf("expected ErrProtectedPath for .git/config write, got %v", err)
	}

	// Sensitive read classifier.
	if !IsSensitiveReadPath(".env.local") || !IsSensitiveReadPath("certs/server.key") || !IsSensitiveReadPath("keys/id_rsa_work") {
		t.Fatalf("expected secret files flagged as sensitive")
	}
	if IsSensitiveReadPath(".env.example") || IsSensitiveReadPath("keys/id_rsa.pub") || IsSensitiveReadPath("main.go") {
		t.Fatalf("expected non-secret files not flagged")
	}

	// Remote POSIX mode.
	remoteGuard := PathGuard{
		Root:     "/srv/repo",
		IsRemote: true,
		EvalSymlinks: func(_ context.Context, p string) (string, error) {
			if strings.HasPrefix(p, "/srv/repo/link") {
				return "/etc/passwd", nil
			}
			return p, nil
		},
	}
	if _, err := remoteGuard.ResolveRead(ctx, "/srv/repo", "src/a.go"); err != nil {
		t.Fatalf("expected remote valid read, got %v", err)
	}
	if _, err := remoteGuard.ResolveRead(ctx, "/srv/repo", "link"); !errors.Is(err, ErrPathOutsideWorkspace) {
		t.Fatalf("expected remote symlink escape blocked, got %v", err)
	}
}

func TestSliceLinesAndValidatePayload(t *testing.T) {
	content := "l1\nl2\nl3\nl4\n"
	line2, lim2 := 2, 2
	if got := SliceLines(content, &line2, &lim2); got != "l2\nl3\n" {
		t.Fatalf("SliceLines got %q, want %q", got, "l2\nl3\n")
	}
	if err := ValidateTextPayload("hello\x00world", 1024); !errors.Is(err, ErrInvalidTextContent) {
		t.Fatalf("expected NUL rejection, got %v", err)
	}
	if err := ValidateTextPayload("toolong", 4); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("expected size rejection, got %v", err)
	}
}

type recordingHost struct {
	mu           sync.Mutex
	updates      []ParsedUpdate
	files        map[string]string
	permReq      RequestPermissionParams
	permDecision func(ctx context.Context, req RequestPermissionParams) (RequestPermissionResult, error)
	exited       chan error
}

func (h *recordingHost) OnSessionUpdate(_ string, u ParsedUpdate) {
	h.mu.Lock()
	h.updates = append(h.updates, u)
	h.mu.Unlock()
}

func (h *recordingHost) RequestPermission(ctx context.Context, req RequestPermissionParams) (RequestPermissionResult, error) {
	h.mu.Lock()
	h.permReq = req
	fn := h.permDecision
	h.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return SelectedPermissionResult(req.Options[0].OptionID), nil
}

func (h *recordingHost) ReadTextFile(_ context.Context, req ReadTextFileParams) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return SliceLines(h.files[req.Path], req.Line, req.Limit), nil
}

func (h *recordingHost) WriteTextFile(_ context.Context, req WriteTextFileParams) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.files == nil {
		h.files = map[string]string{}
	}
	h.files[req.Path] = req.Content
	return nil
}

func (h *recordingHost) CreateTerminal(_ context.Context, _ TerminalCreateParams) (string, error) {
	return "term-1", nil
}
func (h *recordingHost) TerminalOutput(_ context.Context, _, _ string) (TerminalOutputResult, error) {
	code := 0
	return TerminalOutputResult{Output: "ok\n", ExitStatus: &TerminalExitStatus{ExitCode: &code}}, nil
}
func (h *recordingHost) TerminalWaitForExit(_ context.Context, _, _ string) (TerminalWaitForExitResult, error) {
	code := 0
	return TerminalWaitForExitResult{ExitCode: &code}, nil
}
func (h *recordingHost) TerminalKill(_ context.Context, _, _ string) error    { return nil }
func (h *recordingHost) TerminalRelease(_ context.Context, _, _ string) error { return nil }
func (h *recordingHost) OnProcessExit(err error, _ string) {
	if h.exited != nil {
		select {
		case h.exited <- err:
		default:
		}
	}
}

type mockAgentHandler struct {
	mu          sync.Mutex
	canceled    chan string
	permRawJSON json.RawMessage
	blockPrompt chan struct{}
}

func (m *mockAgentHandler) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	switch req.Method {
	case MethodInitialize:
		_ = conn.Reply(ctx, req.ID, InitializeResult{
			ProtocolVersion: ProtocolVersion,
			AgentCapabilities: AgentCapabilities{
				LoadSession: true,
				PromptCapabilities: PromptCapabilities{
					EmbeddedContext: true,
				},
			},
			AgentInfo: &ClientInfo{Name: "mock-acp", Version: "1.0.0"},
		})

	case MethodSessionNew:
		_ = conn.Reply(ctx, req.ID, SessionNewResult{
			SessionID: "sess-42",
			Modes: &SessionModeState{
				CurrentModeID:  "code",
				AvailableModes: []SessionMode{{ID: "code", Name: "Code"}, {ID: "plan", Name: "Plan"}},
			},
		})

	case MethodSessionCancel:
		var p SessionCancelParams
		if req.Params != nil {
			_ = json.Unmarshal(*req.Params, &p)
		}
		if m.canceled != nil {
			select {
			case m.canceled <- p.SessionID:
			default:
			}
		}

	case MethodSessionPrompt:
		var p SessionPromptParams
		_ = json.Unmarshal(*req.Params, &p)
		if m.blockPrompt != nil {
			select {
			case <-m.canceled:
				_ = conn.Reply(ctx, req.ID, SessionPromptResult{StopReason: StopReasonCancelled})
			case <-m.blockPrompt:
				_ = conn.Reply(ctx, req.ID, SessionPromptResult{StopReason: StopReasonEndTurn})
			case <-ctx.Done():
			}
			return
		}
		// 1. Stream thought chunk.
		_ = conn.Notify(ctx, MethodSessionUpdate, map[string]any{
			"sessionId": p.SessionID,
			"update": map[string]any{
				"sessionUpdate": UpdateAgentThoughtChunk,
				"messageId":     "t1",
				"content":       map[string]any{"type": "text", "text": "analyzing..."},
			},
		})
		// 2. Request permission & inspect exact wire nesting.
		var rawPerm json.RawMessage
		if err := conn.Call(ctx, MethodSessionRequestPermission, RequestPermissionParams{
			SessionID: p.SessionID,
			ToolCall:  ToolCallSummary{ToolCallID: "tc-1", Title: "Edit main.go", Kind: "edit"},
			Options: []PermissionOption{
				{OptionID: "opt-allow", Name: "Allow once", Kind: PermissionAllowOnce},
				{OptionID: "opt-reject", Name: "Reject", Kind: PermissionRejectOnce},
			},
		}, &rawPerm); err != nil {
			_ = conn.ReplyWithError(ctx, req.ID, &jsonrpc2.Error{Code: jsonrpc2.CodeInternalError, Message: err.Error()})
			return
		}
		m.mu.Lock()
		m.permRawJSON = rawPerm
		m.mu.Unlock()
		// 3. Call fs/read_text_file & fs/write_text_file.
		var readRes ReadTextFileResult
		_ = conn.Call(ctx, MethodFSReadTextFile, ReadTextFileParams{SessionID: p.SessionID, Path: "/ws/main.go"}, &readRes)
		_ = conn.Call(ctx, MethodFSWriteTextFile, WriteTextFileParams{SessionID: p.SessionID, Path: "/ws/main.go", Content: readRes.Content + "// edited\n"}, nil)
		// 4. Call terminal/create + output + wait + release.
		var termCreate TerminalCreateResult
		_ = conn.Call(ctx, MethodTerminalCreate, TerminalCreateParams{SessionID: p.SessionID, Command: "go", Args: []string{"test"}}, &termCreate)
		var termOut TerminalOutputResult
		_ = conn.Call(ctx, MethodTerminalOutput, TerminalIDParams{SessionID: p.SessionID, TerminalID: termCreate.TerminalID}, &termOut)
		var termWait TerminalWaitForExitResult
		_ = conn.Call(ctx, MethodTerminalWaitForExit, TerminalIDParams{SessionID: p.SessionID, TerminalID: termCreate.TerminalID}, &termWait)
		_ = conn.Call(ctx, MethodTerminalRelease, TerminalIDParams{SessionID: p.SessionID, TerminalID: termCreate.TerminalID}, nil)
		// 5. Stream tool_call_update with diff + agent_message_chunk in order.
		_ = conn.Notify(ctx, MethodSessionUpdate, map[string]any{
			"sessionId": p.SessionID,
			"update": map[string]any{
				"sessionUpdate": UpdateToolCallUpdate,
				"toolCallId":    "tc-1",
				"status":        "completed",
				"content": []map[string]any{{
					"type":    "diff",
					"path":    "/ws/main.go",
					"oldText": "package main\n",
					"newText": "package main\n// edited\n",
				}},
			},
		})
		for _, tok := range []string{"Hello ", "ACP ", "world!"} {
			_ = conn.Notify(ctx, MethodSessionUpdate, map[string]any{
				"sessionId": p.SessionID,
				"update": map[string]any{
					"sessionUpdate": UpdateAgentMessageChunk,
					"messageId":     "m1",
					"content":       map[string]any{"type": "text", "text": tok},
				},
			})
		}
		_ = conn.Reply(ctx, req.ID, SessionPromptResult{StopReason: StopReasonEndTurn})
	}
}

func TestClientFullProtocolFlow(t *testing.T) {
	cSide, sSide := newPipePair()
	agent := &mockAgentHandler{}
	srvConn := jsonrpc2.NewConn(
		context.Background(),
		jsonrpc2.NewBufferedStream(sSide, NDJSONObjectCodec{}),
		jsonrpc2.AsyncHandler(agent),
		jsonrpc2.SetLogger(log.New(io.Discard, "", 0)),
	)
	defer srvConn.Close()

	host := &recordingHost{
		files: map[string]string{"/ws/main.go": "package main\n"},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, err := StartStreamWithStderr(ctx, StartOptions{
		AgentID: "mock",
		Command: "mock-acp",
		Capabilities: ClientCapabilities{
			FS:       &FileSystemCapabilities{ReadTextFile: true, WriteTextFile: true},
			Terminal: true,
		},
	}, cSide, NewTailBuffer(4096), nil, nil, host)
	if err != nil {
		t.Fatalf("StartStreamWithStderr failed: %v", err)
	}
	defer client.Close()

	if !client.InitResult().AgentCapabilities.LoadSession {
		t.Fatalf("expected LoadSession capability")
	}

	sess, err := client.NewSession(ctx, "/ws", nil)
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	if sess.SessionID != "sess-42" || sess.Modes == nil || sess.Modes.CurrentModeID != "code" {
		t.Fatalf("unexpected session result: %+v", sess)
	}

	res, err := client.Prompt(ctx, sess.SessionID, []ContentBlock{{Type: "text", Text: "update main.go"}})
	if err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}
	if res.StopReason != StopReasonEndTurn {
		t.Fatalf("expected end_turn, got %q", res.StopReason)
	}

	// Verify double-nested outcome wire format per ACP spec.
	agent.mu.Lock()
	permRaw := string(agent.permRawJSON)
	agent.mu.Unlock()
	if !strings.Contains(permRaw, `"outcome":{"outcome":"selected","optionId":"opt-allow"}`) {
		t.Fatalf("unexpected permission response wire format: %s", permRaw)
	}

	// Verify write callback updated file and streaming chunks preserved exact order.
	host.mu.Lock()
	gotFile := host.files["/ws/main.go"]
	updates := append([]ParsedUpdate(nil), host.updates...)
	host.mu.Unlock()
	if gotFile != "package main\n// edited\n" {
		t.Fatalf("unexpected written file: %q", gotFile)
	}
	var msg strings.Builder
	sawDiff := false
	for _, u := range updates {
		if u.Kind == UpdateAgentMessageChunk && u.Content != nil {
			msg.WriteString(u.Content.Text)
		}
		if u.Kind == UpdateToolCallUpdate && u.ToolCall != nil && len(u.ToolCall.Content) > 0 && u.ToolCall.Content[0].Type == "diff" {
			sawDiff = true
		}
	}
	if msg.String() != "Hello ACP world!" {
		t.Fatalf("streaming message out of order or missing: %q", msg.String())
	}
	if !sawDiff {
		t.Fatalf("expected tool_call_update diff content")
	}
}

func TestClientCancelTurn(t *testing.T) {
	cSide, sSide := newPipePair()
	agent := &mockAgentHandler{
		canceled:    make(chan string, 1),
		blockPrompt: make(chan struct{}),
	}
	srvConn := jsonrpc2.NewConn(
		context.Background(),
		jsonrpc2.NewBufferedStream(sSide, NDJSONObjectCodec{}),
		jsonrpc2.AsyncHandler(agent),
		jsonrpc2.SetLogger(log.New(io.Discard, "", 0)),
	)
	defer srvConn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := StartStreamWithStderr(ctx, StartOptions{Command: "mock"}, cSide, nil, nil, nil, &recordingHost{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	sess, err := client.NewSession(ctx, "/ws", nil)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan SessionPromptResult, 1)
	go func() {
		res, _ := client.Prompt(ctx, sess.SessionID, []ContentBlock{{Type: "text", Text: "long task"}})
		done <- res
	}()
	time.Sleep(30 * time.Millisecond)
	if err := client.Cancel(ctx, sess.SessionID); err != nil {
		t.Fatalf("Cancel failed: %v", err)
	}
	select {
	case res := <-done:
		if res.StopReason != StopReasonCancelled {
			t.Fatalf("expected cancelled stopReason, got %q", res.StopReason)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cancelled prompt response")
	}
}

func TestApprovalMemoryAndPermissionQueue(t *testing.T) {
	mem := NewApprovalMemory()
	req := RequestPermissionParams{
		SessionID: "s1",
		ToolCall:  ToolCallSummary{ToolCallID: "tc1", Kind: "execute", Title: "Run tests", RawInput: json.RawMessage(`{"command":"go test ./..."}`)},
		Options: []PermissionOption{
			{OptionID: "once", Kind: PermissionAllowOnce},
			{OptionID: "always", Kind: PermissionAllowAlways},
		},
	}
	if _, _, ok := mem.Check("/ws/a", req); ok {
		t.Fatal("expected empty approval memory")
	}
	mem.Record("/ws/a", req, req.Options[1])
	optID, kind, ok := mem.Check("/ws/a", req)
	if !ok || optID != "always" || kind != PermissionAllowAlways {
		t.Fatalf("expected remembered allow_always, got (%q, %q, %v)", optID, kind, ok)
	}
	// Must not leak across workspaces!
	if _, _, ok := mem.Check("/ws/b", req); ok {
		t.Fatal("approval memory leaked across workspace boundary")
	}
	// Different command must not match execute prefix!
	otherCmd := req
	otherCmd.ToolCall.RawInput = json.RawMessage(`{"command":"rm -rf /"}`)
	if _, _, ok := mem.Check("/ws/a", otherCmd); ok {
		t.Fatal("approval memory matched unrelated shell executable")
	}
	mem.Reset()
	if mem.Count() != 0 {
		t.Fatalf("expected 0 entries after Reset")
	}

	// PermissionQueue FIFO and CancelAll.
	q := NewPermissionQueue()
	p1 := q.Enqueue("Claude", req)
	p2 := q.Enqueue("Claude", req)
	if q.Front() != p1 || q.Len() != 2 {
		t.Fatalf("unexpected queue state")
	}
	q.Resolve(p1.ID, SelectedPermissionResult("once"))
	if res := <-p1.ResultChan(); res.Outcome.Outcome != OutcomeSelected || res.Outcome.OptionID != "once" {
		t.Fatalf("unexpected p1 outcome: %+v", res)
	}
	if q.Front() != p2 {
		t.Fatalf("expected p2 at front")
	}
	q.CancelAll()
	if res := <-p2.ResultChan(); res.Outcome.Outcome != OutcomeCancelled {
		t.Fatalf("expected p2 cancelled, got %+v", res)
	}
}

// Helper subprocess test verifying real OS process start, stderr TailBuffer, and clean teardown.
func TestHelperACPProcess(t *testing.T) {
	if os.Getenv("SUNBOOK_TEST_ACP_HELPER") != "1" {
		return
	}
	_, _ = os.Stderr.WriteString("helper stderr boot\n")
	if pidFile := os.Getenv("SUNBOOK_TEST_ACP_GRANDCHILD_PID_FILE"); pidFile != "" && runtime.GOOS != "windows" {
		child := exec.Command("sleep", "30")
		if err := child.Start(); err == nil {
			_ = os.WriteFile(pidFile, []byte(strconv.Itoa(child.Process.Pid)), 0644)
		}
	}
	if os.Getenv("SUNBOOK_TEST_ACP_CRASH") == "1" {
		rw := &pipeConn{r: os.Stdin, w: os.Stdout}
		agent := &mockAgentHandler{}
		conn := jsonrpc2.NewConn(
			context.Background(),
			jsonrpc2.NewBufferedStream(rw, NDJSONObjectCodec{}),
			jsonrpc2.AsyncHandler(agent),
			jsonrpc2.SetLogger(log.New(io.Discard, "", 0)),
		)
		go func() {
			time.Sleep(80 * time.Millisecond)
			_, _ = os.Stderr.WriteString("fatal crash detail\n")
			os.Exit(42)
		}()
		<-conn.DisconnectNotify()
		os.Exit(0)
	}
	rw := &pipeConn{r: os.Stdin, w: os.Stdout}
	agent := &mockAgentHandler{}
	conn := jsonrpc2.NewConn(
		context.Background(),
		jsonrpc2.NewBufferedStream(rw, NDJSONObjectCodec{}),
		jsonrpc2.AsyncHandler(agent),
		jsonrpc2.SetLogger(log.New(io.Discard, "", 0)),
	)
	<-conn.DisconnectNotify()
	os.Exit(0)
}

func TestStartLocalSubprocessLifecycleAndGrandchildCleanup(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := Start(ctx, StartOptions{
		AgentID: "helper",
		Command: exe,
		Args:    []string{"-test.run=^TestHelperACPProcess$"},
		Env: map[string]string{
			"SUNBOOK_TEST_ACP_HELPER":              "1",
			"SUNBOOK_TEST_ACP_GRANDCHILD_PID_FILE": pidFile,
		},
		Root: t.TempDir(),
	}, &recordingHost{})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if client.InitResult().AgentInfo == nil || client.InitResult().AgentInfo.Name != "mock-acp" {
		t.Fatalf("unexpected init result: %+v", client.InitResult())
	}
	if !strings.Contains(client.RecentStderr(), "helper stderr boot") {
		t.Fatalf("expected stderr captured, got %q", client.RecentStderr())
	}
	// Wait briefly for helper to record grandchild PID.
	var grandchildPID int
	if runtime.GOOS != "windows" {
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if raw, rerr := os.ReadFile(pidFile); rerr == nil {
				if p, perr := strconv.Atoi(strings.TrimSpace(string(raw))); perr == nil && p > 0 {
					grandchildPID = p
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
		}
		if grandchildPID <= 0 {
			t.Fatal("expected helper subprocess to spawn background grandchild")
		}
	}

	client.Close()
	select {
	case <-client.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("subprocess did not exit after Close")
	}
	if grandchildPID > 0 && procGroupAlive(client.pid) {
		t.Fatalf("orphan grandchild process %d still alive in pgid %d after Close", grandchildPID, client.pid)
	}
}

func TestSubprocessCrashTriggersOnProcessExit(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exitCh := make(chan string, 1)
	host := &recordingHost{}
	exitHost := &crashObservingHost{recordingHost: host, onExit: func(e error, stderr string) {
		exitCh <- fmt.Sprintf("%v|%s", e, stderr)
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := Start(ctx, StartOptions{
		AgentID: "crash-helper",
		Command: exe,
		Args:    []string{"-test.run=^TestHelperACPProcess$"},
		Env: map[string]string{
			"SUNBOOK_TEST_ACP_HELPER": "1",
			"SUNBOOK_TEST_ACP_CRASH":  "1",
		},
		Root: t.TempDir(),
	}, exitHost)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer client.Close()
	select {
	case got := <-exitCh:
		if !strings.Contains(got, "fatal crash detail") {
			t.Fatalf("expected stderr tail on crash callback, got %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("expected OnProcessExit to fire on subprocess crash")
	}
}

type crashObservingHost struct {
	*recordingHost
	onExit func(error, string)
}

func (h *crashObservingHost) OnProcessExit(err error, stderrTail string) {
	if h.onExit != nil {
		h.onExit(err, stderrTail)
	}
}

func TestParseSessionUpdateAllVariantsAndPresets(t *testing.T) {
	rawUpdates := []string{
		`{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"hi"}}`,
		`{"sessionUpdate":"plan","entries":[{"content":"step 1","status":"in_progress"}]}`,
		`{"sessionUpdate":"tool_call","toolCallId":"t1","title":"Read file","kind":"read","status":"pending"}`,
		`{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"review","description":"Review"}]}`,
		`{"sessionUpdate":"current_mode_update","currentModeId":"plan"}`,
		`{"sessionUpdate":"config_option_update","configOptions":[{"id":"model","name":"Model","currentValue":"sonnet"}]}`,
		`{"sessionUpdate":"vendor_future_event","payload":123}`,
	}
	for _, raw := range rawUpdates {
		u, err := ParseSessionUpdate(json.RawMessage(raw))
		if err != nil {
			t.Fatalf("ParseSessionUpdate(%s) failed: %v", raw, err)
		}
		if u.Kind == "" {
			t.Fatalf("expected non-empty Kind for %s", raw)
		}
	}
	uUnknown, err := ParseSessionUpdate(json.RawMessage(`{"sessionUpdate":"vendor_future_event","x":1}`))
	if err != nil || uUnknown.Kind != "vendor_future_event" || len(uUnknown.Raw) == 0 {
		t.Fatalf("expected unknown update preserved cleanly, got %+v err=%v", uUnknown, err)
	}

	// Presets & ProbeAgents & CapabilitiesFromConfig.
	agents := config.DefaultAgents()
	resolved := ResolveAgents(agents)
	if len(resolved) < 5 {
		t.Fatalf("expected 5 default presets, got %d", len(resolved))
	}
	probed := ProbeAgents(context.Background(), agents, func(_ context.Context, bin string) (string, error) {
		if bin == "claude-code-acp" {
			return "/usr/local/bin/claude-code-acp", nil
		}
		return "", errors.New("not found")
	})
	foundAvail := false
	for _, d := range probed {
		if d.ID == "claude" && d.Available && d.ResolvedPath == "/usr/local/bin/claude-code-acp" {
			foundAvail = true
		}
	}
	if !foundAvail {
		t.Fatalf("expected ProbeAgents to mark claude available via legacy binary alias: %+v", probed)
	}

	// Verify npx fallback + priority sorting (direct binary > npx fallback > unavailable).
	probedNPX := ProbeAgents(context.Background(), map[string]config.AgentConfig{
		"claude":   {Name: "Claude Code (ACP)", Command: "claude-code-acp", Args: []string{"--debug"}},
		"codex":    {Name: "Codex (ACP)", Command: "codex-acp"},
		"opencode": {Name: "OpenCode (ACP)", Command: "opencode", Args: []string{"acp"}},
		"goose":    {Name: "Goose (ACP)", Command: "goose", Args: []string{"acp"}},
	}, func(_ context.Context, bin string) (string, error) {
		switch bin {
		case "opencode":
			return "/opt/homebrew/bin/opencode", nil
		case "npx":
			return "/opt/homebrew/bin/npx", nil
		}
		return "", errors.New("not found")
	})
	if len(probedNPX) != 4 || probedNPX[0].ID != "opencode" || probedNPX[0].Launch.ViaFallback {
		t.Fatalf("expected direct binary opencode sorted first, got %+v", probedNPX)
	}
	var claudeDesc, codexDesc, gooseDesc *AgentDescriptor
	for i := range probedNPX {
		switch probedNPX[i].ID {
		case "claude":
			claudeDesc = &probedNPX[i]
		case "codex":
			codexDesc = &probedNPX[i]
		case "goose":
			gooseDesc = &probedNPX[i]
		}
	}
	if claudeDesc == nil || !claudeDesc.Available || !claudeDesc.Launch.ViaFallback ||
		claudeDesc.Launch.Command != "/opt/homebrew/bin/npx" ||
		len(claudeDesc.Launch.Args) != 4 || claudeDesc.Launch.Args[2] != "@agentclientprotocol/claude-agent-acp" || claudeDesc.Launch.Args[3] != "--debug" ||
		claudeDesc.Launch.MinInitTimeout < 60*time.Second {
		t.Fatalf("unexpected claude npx fallback: %+v", claudeDesc)
	}
	if codexDesc == nil || !codexDesc.Available || !codexDesc.Launch.ViaFallback ||
		len(codexDesc.Launch.Args) < 3 || codexDesc.Launch.Args[2] != "@agentclientprotocol/codex-acp" {
		t.Fatalf("unexpected codex npx fallback: %+v", codexDesc)
	}
	if gooseDesc == nil || gooseDesc.Available || gooseDesc.Launch.InstallHint == "" {
		t.Fatalf("expected goose unavailable with install hint, got %+v", gooseDesc)
	}
	// Custom command on claude must NOT be silently replaced with npx.
	customLaunch := ResolveAgentLaunch(context.Background(), "claude", config.AgentConfig{Command: "/custom/my-claude-acp"}, func(_ context.Context, bin string) (string, error) {
		if bin == "npx" {
			return "/opt/homebrew/bin/npx", nil
		}
		return "", errors.New("not found")
	})
	if customLaunch.Available {
		t.Fatalf("expected custom non-preset command not to fall back to npx: %+v", customLaunch)
	}
	falseVal := false
	caps := CapabilitiesFromConfig(config.AgentConfig{EnableFS: &falseVal, EnableTerminal: &falseVal})
	if caps.FS != nil || caps.Terminal {
		t.Fatalf("expected disabled capabilities omitted, got %+v", caps)
	}
}

func TestClientWriteTimeoutWatchdog(t *testing.T) {
	// Pipe where nobody reads client's writes -> write blocks -> guardWrite fires.
	rClient, wServer := io.Pipe()
	rServer, wClient := io.Pipe()
	defer rClient.Close()
	defer wServer.Close()
	defer rServer.Close()
	defer wClient.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := StartStreamWithStderr(ctx, StartOptions{
		Command:      "stalled-pipe",
		InitTimeout:  500 * time.Millisecond,
		WriteTimeout: 80 * time.Millisecond,
	}, &pipeConn{r: rClient, w: wClient}, nil, nil, nil, &recordingHost{})
	if err == nil {
		t.Fatal("expected stalled pipe StartStreamWithStderr to fail via write watchdog")
	}
}

func TestSessionConfigOptionsUnmarshalAndRPC(t *testing.T) {
	raw := `[
		{
			"id": "model",
			"name": "Model",
			"category": "model",
			"type": "select",
			"currentValue": "gpt-5.4",
			"options": [
				{
					"group": "gpt5",
					"name": "GPT-5 Series",
					"options": [
						{"value": "gpt-5.4", "name": "GPT-5.4", "description": "Latest flagship"},
						{"value": "gpt-5.3-codex", "name": "GPT-5.3 Codex"}
					]
				}
			]
		},
		{
			"id": "reasoning_effort",
			"name": "Reasoning Effort",
			"category": "thought_level",
			"type": "select",
			"currentValue": "medium",
			"options": [
				{"value": "low", "name": "Low"},
				{"value": "medium", "name": "Medium"},
				{"value": "high", "name": "High"}
			]
		},
		{
			"id": "web_search",
			"name": "Web Search",
			"type": "boolean",
			"currentValue": true
		}
	]`
	var opts []SessionConfigOption
	if err := json.Unmarshal([]byte(raw), &opts); err != nil {
		t.Fatalf("Unmarshal configOptions failed: %v", err)
	}
	if len(opts) != 3 {
		t.Fatalf("expected 3 options, got %d", len(opts))
	}
	if len(opts[0].Options) != 2 || opts[0].Options[0].Group != "GPT-5 Series" || opts[0].EffectiveValueLabel() != "GPT-5.4" {
		t.Fatalf("unexpected grouped model option: %+v", opts[0])
	}
	if opts[1].Category != "thought_level" || len(opts[1].Options) != 3 || opts[1].EffectiveValueLabel() != "Medium" {
		t.Fatalf("unexpected reasoning_effort option: %+v", opts[1])
	}
	if opts[2].CurrentValue != "true" || len(opts[2].Options) != 2 || opts[2].EffectiveValueLabel() != "On" {
		t.Fatalf("unexpected boolean option: %+v", opts[2])
	}

	// Verify Client.SetConfigOption and Client.SetModel round-trip.
	cConn, sConn := newPipePair()
	defer cConn.Close()
	defer sConn.Close()

	var gotCfgID, gotCfgVal, gotModelID string
	srv := jsonrpc2.NewConn(context.Background(), jsonrpc2.NewBufferedStream(sConn, NDJSONObjectCodec{}), jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case MethodInitialize:
			return InitializeResult{ProtocolVersion: ProtocolVersion}, nil
		case MethodSessionSetConfigOption:
			var p SessionSetConfigOptionParams
			_ = json.Unmarshal(*req.Params, &p)
			gotCfgID, gotCfgVal = p.ConfigID, p.Value
			return SessionSetConfigOptionResult{
				ConfigOptions: []SessionConfigOption{{
					ID: "reasoning_effort", Name: "Reasoning Effort", Category: "thought_level",
					CurrentValue: p.Value,
					Options:      []ConfigOptionValue{{Value: "low", Name: "Low"}, {Value: "high", Name: "High"}},
				}},
			}, nil
		case MethodSessionSetModel:
			var p SessionSetModelParams
			_ = json.Unmarshal(*req.Params, &p)
			gotModelID = p.ModelID
			return map[string]any{}, nil
		}
		return map[string]any{}, nil
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cl, err := StartStreamWithStderr(ctx, StartOptions{Command: "mock-codex"}, cConn, nil, nil, nil, &recordingHost{})
	if err != nil {
		t.Fatalf("StartStreamWithStderr failed: %v", err)
	}
	defer cl.Close()

	res, err := cl.SetConfigOption(ctx, "sess-1", "reasoning_effort", "high")
	if err != nil {
		t.Fatalf("SetConfigOption failed: %v", err)
	}
	if gotCfgID != "reasoning_effort" || gotCfgVal != "high" || len(res.ConfigOptions) != 1 || res.ConfigOptions[0].CurrentValue != "high" {
		t.Fatalf("unexpected SetConfigOption result: id=%q val=%q res=%+v", gotCfgID, gotCfgVal, res)
	}
	if err := cl.SetModel(ctx, "sess-1", "gpt-5.4"); err != nil {
		t.Fatalf("SetModel failed: %v", err)
	}
	if gotModelID != "gpt-5.4" {
		t.Fatalf("SetModel got %q, want gpt-5.4", gotModelID)
	}
}

func TestCommandRiskSafeReadOnlyPipelines(t *testing.T) {
	lowCases := []string{
		"git status",
		"git log -n 5 | head -n 10",
		"grep -rn foo internal/ | wc -l",
		"ls -la | sort | uniq -c | head -n 20",
		"go list ./...",
		"go doc fmt.Println",
		"git branch -a",
		"git remote -v",
		"git config --list",
		"go version",
		"diff -u a.go b.go | head -n 40",
	}
	for _, cmd := range lowCases {
		if risk, _ := ClassifyCommandRisk(cmd); risk != RiskLow {
			t.Fatalf("expected RiskLow for %q, got %v", cmd, risk)
		}
	}

	nonLowCases := []string{
		"git branch -D old-branch",
		"git branch new-branch",
		"git tag v1.0.0",
		"git config user.name attacker",
		"sort -o out.txt in.txt",
		"cat a.go | tee b.go",
		"ls -la > out.txt",
		"ls && rm -rf /tmp/foo",
		"ls || echo bad",
		"git status; whoami",
		"cat $(echo secret)",
		"echo `id`",
		"go env -w GOPROXY=evil",
	}
	for _, cmd := range nonLowCases {
		if risk, _ := ClassifyCommandRisk(cmd); risk == RiskLow {
			t.Fatalf("expected non-RiskLow for %q, got RiskLow", cmd)
		}
	}
}

func TestACPSessionHistoryStoreAndListRPC(t *testing.T) {
	baseDir := t.TempDir()
	wsKey := "/tmp/project-a"
	now := time.Now().Truncate(time.Second)

	rec1 := SessionRecord{
		SessionID:    "sess-old",
		AgentID:      "codex",
		AgentName:    "Codex (ACP)",
		WorkspaceKey: wsKey,
		CWD:          wsKey,
		Title:        "Investigate cache hit rate",
		Model:        "gpt-5.4",
		TurnCount:    2,
		CreatedAt:    now.Add(-2 * time.Hour),
		UpdatedAt:    now.Add(-1 * time.Hour),
		Messages: []SessionPreviewMessage{
			{Role: "user", Text: "Check cache hit rate", Timestamp: now.Add(-2 * time.Hour)},
			{Role: "assistant", Text: "Cache ratio is 91%.", Timestamp: now.Add(-1 * time.Hour)},
		},
	}
	rec2 := SessionRecord{
		SessionID:    "sess-new",
		AgentID:      "codex",
		AgentName:    "Codex (ACP)",
		WorkspaceKey: wsKey,
		CWD:          wsKey,
		Title:        "Refactor auth middleware",
		TurnCount:    1,
		CreatedAt:    now.Add(-10 * time.Minute),
		UpdatedAt:    now,
	}
	if err := SaveSessionRecord(baseDir, rec1); err != nil {
		t.Fatalf("SaveSessionRecord rec1: %v", err)
	}
	if err := SaveSessionRecord(baseDir, rec2); err != nil {
		t.Fatalf("SaveSessionRecord rec2: %v", err)
	}
	list, err := ListSessionRecords(baseDir, wsKey, "codex", 10)
	if err != nil || len(list) != 2 || list[0].SessionID != "sess-new" || list[1].SessionID != "sess-old" {
		t.Fatalf("unexpected ListSessionRecords: %+v err=%v", list, err)
	}
	if err := RenameSessionRecord(baseDir, wsKey, "codex", "sess-old", "Cache audit"); err != nil {
		t.Fatalf("RenameSessionRecord: %v", err)
	}
	loaded, ok := LoadSessionRecord(baseDir, wsKey, "codex", "sess-old")
	if !ok || loaded.Title != "Cache audit" || len(loaded.Messages) != 2 {
		t.Fatalf("unexpected loaded renamed record: ok=%v rec=%+v", ok, loaded)
	}

	merged := MergeRemoteSessions(list, []SessionInfo{
		{SessionID: "sess-remote-1", Title: "Remote CLI session", UpdatedAt: now.Add(5 * time.Minute).UTC().Format(time.RFC3339)},
		{SessionID: "sess-old", Title: "Old title from server"},
	}, "codex", "Codex (ACP)", wsKey, true)
	if len(merged) != 3 || merged[0].SessionID != "sess-remote-1" || !merged[0].Remote || !merged[0].Loadable {
		t.Fatalf("unexpected MergeRemoteSessions: %+v", merged)
	}

	if err := DeleteSessionRecord(baseDir, wsKey, "codex", "sess-new"); err != nil {
		t.Fatalf("DeleteSessionRecord: %v", err)
	}
	if _, ok := LoadSessionRecord(baseDir, wsKey, "codex", "sess-new"); ok {
		t.Fatal("expected deleted record to be absent")
	}

	// Verify Client.ListSessions RPC round-trip.
	cConn, sConn := newPipePair()
	defer cConn.Close()
	defer sConn.Close()

	srv := jsonrpc2.NewConn(context.Background(), jsonrpc2.NewBufferedStream(sConn, NDJSONObjectCodec{}), jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case MethodInitialize:
			return InitializeResult{
				ProtocolVersion: ProtocolVersion,
				AgentCapabilities: AgentCapabilities{
					LoadSession:         true,
					SessionCapabilities: SessionCapabilities{List: &SessionListCapabilities{}},
				},
			}, nil
		case MethodSessionList:
			return SessionListResult{
				Sessions: []SessionInfo{{SessionID: "codex-42", Title: "Fix tests", CWD: wsKey}},
			}, nil
		}
		return map[string]any{}, nil
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cl, err := StartStreamWithStderr(ctx, StartOptions{Command: "codex-acp"}, cConn, nil, nil, nil, &recordingHost{})
	if err != nil {
		t.Fatalf("StartStreamWithStderr: %v", err)
	}
	defer cl.Close()
	if cl.InitResult().AgentCapabilities.SessionCapabilities.List == nil {
		t.Fatal("expected SessionCapabilities.List advertised")
	}
	res, err := cl.ListSessions(ctx, wsKey, "")
	if err != nil || len(res.Sessions) != 1 || res.Sessions[0].SessionID != "codex-42" {
		t.Fatalf("ListSessions got %+v err=%v", res, err)
	}
}

func TestACPSessionHistoryHashedIDsNoCollisionAndIdentityCheck(t *testing.T) {
	baseDir := t.TempDir()
	wsKey := "/tmp/project-collision"
	now := time.Now().Truncate(time.Second)

	// Two distinct session IDs whose naive sanitized form would collide ("sess_a_b").
	id1 := "sess/a:b"
	id2 := "sess_a_b"
	if err := SaveSessionRecord(baseDir, SessionRecord{
		SessionID: id1, AgentID: "codex", WorkspaceKey: wsKey, Title: "First session", UpdatedAt: now,
	}); err != nil {
		t.Fatalf("save id1: %v", err)
	}
	if err := SaveSessionRecord(baseDir, SessionRecord{
		SessionID: id2, AgentID: "codex", WorkspaceKey: wsKey, Title: "Second session", UpdatedAt: now.Add(time.Second),
	}); err != nil {
		t.Fatalf("save id2: %v", err)
	}

	got1, ok1 := LoadSessionRecord(baseDir, wsKey, "codex", id1)
	got2, ok2 := LoadSessionRecord(baseDir, wsKey, "codex", id2)
	if !ok1 || got1.SessionID != id1 || got1.Title != "First session" {
		t.Fatalf("LoadSessionRecord(%q) corrupted: ok=%v rec=%+v", id1, ok1, got1)
	}
	if !ok2 || got2.SessionID != id2 || got2.Title != "Second session" {
		t.Fatalf("LoadSessionRecord(%q) corrupted: ok=%v rec=%+v", id2, ok2, got2)
	}
	all, err := ListSessionRecords(baseDir, wsKey, "codex", 10)
	if err != nil || len(all) != 2 {
		t.Fatalf("expected 2 distinct records, got %+v err=%v", all, err)
	}

	// Tampering internal sessionId inside the JSON file must fail identity verification on LoadSessionRecord.
	p1 := sessionRecordPath(baseDir, wsKey, "codex", id1)
	tampered := `{"sessionId":"different-id","agentId":"codex","title":"Tampered"}`
	if err := os.WriteFile(p1, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadSessionRecord(baseDir, wsKey, "codex", id1); ok {
		t.Fatal("LoadSessionRecord must reject mismatched record sessionId")
	}
}
