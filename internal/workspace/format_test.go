package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sunbook/internal/config"
)

func TestLocalBackendFormatExternalSuccessAndCustomExitCode(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fmt.sh")
	body := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--exit2\" ]; then tr 'a-z' 'A-Z'; exit 2; fi\n" +
		"if [ \"$1\" = \"--literal\" ]; then printf '%s' \"$2\"; exit 0; fi\n" +
		"tr 'a-z' 'A-Z'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	b := NewLocalBackend()
	res, err := b.FormatExternal(context.Background(), FormatRequest{
		Root:       dir,
		Filename:   filepath.Join(dir, "a.txt"),
		Content:    "hello\n",
		Command:    script,
		TimeoutSec: 5,
	})
	if err != nil {
		t.Fatalf("FormatExternal failed: %v", err)
	}
	if res.Output != "HELLO\n" || !res.Changed || res.NotFound || res.ExitCode != 0 {
		t.Fatalf("unexpected FormatResult: %+v", res)
	}

	// Custom exit code allowed.
	res2, err := b.FormatExternal(context.Background(), FormatRequest{
		Root:      dir,
		Content:   "abc",
		Command:   script,
		Args:      []string{"--exit2"},
		ExitCodes: []int{0, 2},
	})
	if err != nil || res2.Output != "ABC" || res2.ExitCode != 2 {
		t.Fatalf("expected allowed exit code 2 to succeed, got (%+v, %v)", res2, err)
	}

	// Shell metacharacters must be passed literally without shell expansion.
	res3, err := b.FormatExternal(context.Background(), FormatRequest{
		Root:    dir,
		Content: "",
		Command: script,
		Args:    []string{"--literal", "$(id);echo_pwn"},
	})
	if err != nil || res3.Output != "$(id);echo_pwn" {
		t.Fatalf("expected literal arg without shell expansion, got (%+v, %v)", res3, err)
	}
}

func TestLocalBackendFormatExternalNotFoundTimeoutAndValidation(t *testing.T) {
	b := NewLocalBackend()
	dir := t.TempDir()

	// Missing binary returns NotFound=true, err=nil.
	res, err := b.FormatExternal(context.Background(), FormatRequest{
		Root:    dir,
		Content: "x",
		Command: "definitely-nonexistent-sunbook-formatter-xyz",
	})
	if err != nil || !res.NotFound {
		t.Fatalf("expected NotFound=true and nil err, got (%+v, %v)", res, err)
	}

	// Control character in command rejected before exec.
	if _, err := b.FormatExternal(context.Background(), FormatRequest{
		Root:    dir,
		Content: "x",
		Command: "cat\n",
	}); err == nil {
		t.Fatal("expected validation error for newline in command")
	}

	// Input size cap enforced.
	oversize := strings.Repeat("a", config.MaxFormatterIOBytes+1)
	if _, err := b.FormatExternal(context.Background(), FormatRequest{
		Root:    dir,
		Content: oversize,
		Command: "cat",
	}); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("expected input size limit error, got %v", err)
	}

	// Timeout kills sleeping formatter cleanly.
	sleeper := filepath.Join(dir, "sleep.sh")
	if err := os.WriteFile(sleeper, []byte("#!/bin/sh\nsleep 10\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := b.FormatExternal(context.Background(), FormatRequest{
		Root:       dir,
		Content:    "x",
		Command:    sleeper,
		TimeoutSec: 1,
	}); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error, got %v", err)
	}
}
