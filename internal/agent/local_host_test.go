package agent

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLocalHostCommandTimeoutKillsBackgroundChildren(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix shell semantics")
	}
	h := NewLocalHostEnv(t.TempDir(), false, true)
	start := time.Now()
	res, err := h.RunHostCommand(context.Background(), CommandRequest{Command: "sleep 30 & echo hi", Timeout: 2 * time.Second}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if el := time.Since(start); el > 8*time.Second {
		t.Fatalf("background child kept command alive for %v", el)
	}
	if !strings.Contains(res.Output, "hi") || res.ExitCode != 0 {
		t.Fatalf("unexpected result %+v", res)
	}

	start = time.Now()
	res, _ = h.RunHostCommand(context.Background(), CommandRequest{Command: "sleep 30", Timeout: 500 * time.Millisecond}, nil)
	if !res.TimedOut || time.Since(start) > 5*time.Second {
		t.Fatalf("expected prompt timeout, got %+v after %v", res, time.Since(start))
	}
}

func TestLocalHostReadOnlyRefusesCommands(t *testing.T) {
	h := NewLocalHostEnv(t.TempDir(), true, true)
	if _, err := h.RunHostCommand(context.Background(), CommandRequest{Command: "echo hi"}, nil); err == nil {
		t.Fatal("read-only host must refuse commands")
	}
}

func TestLocalHostWritePreservesCRLFAndBOM(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(p, []byte("\xef\xbb\xbfone\r\ntwo\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	h := NewLocalHostEnv(dir, false, false)
	out, err := h.WriteWorkspaceText(context.Background(), p, "one\nTWO\n", "test")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	if string(got) != "\xef\xbb\xbfone\r\nTWO\r\n" {
		t.Fatalf("line endings/BOM not preserved: %q", got)
	}
	if out.Added != 1 || out.Removed != 1 {
		t.Fatalf("diff should only touch one line, got +%d -%d", out.Added, out.Removed)
	}
}

func TestSanitizedCommandEnvStripsProviderKeys(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-test")
	t.Setenv("MY_CUSTOM_KEY", "x")
	t.Setenv("SUNBOOK_AGENT_SECRET_X", "y")
	for _, kv := range SanitizedCommandEnv("my_custom_key") {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "OPENAI_API_KEY", "MY_CUSTOM_KEY", "SUNBOOK_AGENT_SECRET_X":
			t.Fatalf("%s leaked into command env", k)
		}
	}
}
