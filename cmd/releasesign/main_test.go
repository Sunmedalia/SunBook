package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseSignPubkeySignAndVerifyRoundTrip(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_RELEASE_SIGN_KEY", hex.EncodeToString(priv.Seed()))

	parsed, err := parsePrivateKey(os.Getenv("TEST_RELEASE_SIGN_KEY"))
	if err != nil {
		t.Fatalf("parsePrivateKey(seed) failed: %v", err)
	}
	derivedPub := parsed.Public().(ed25519.PublicKey)
	if hex.EncodeToString(derivedPub) != hex.EncodeToString(pub) {
		t.Fatalf("derived pubkey mismatch: got %x want %x", derivedPub, pub)
	}

	dir := t.TempDir()
	sumsPath := filepath.Join(dir, "SHA256SUMS")
	sigPath := filepath.Join(dir, "SHA256SUMS.sig")
	content := strings.Repeat("a", 64) + "  sunbook_0.5.6_linux_amd64.tar.gz\n"
	if err := os.WriteFile(sumsPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	if err := runSign([]string{"--key-env", "TEST_RELEASE_SIGN_KEY", "--input", sumsPath, "--output", sigPath}); err != nil {
		t.Fatalf("runSign failed: %v", err)
	}
	if err := runVerify([]string{"--pubkey", hex.EncodeToString(pub), "--input", sumsPath, "--sig", sigPath}); err != nil {
		t.Fatalf("runVerify failed: %v", err)
	}
	if err := os.WriteFile(sumsPath, []byte(content+"tampered\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := runVerify([]string{"--pubkey", hex.EncodeToString(pub), "--input", sumsPath, "--sig", sigPath}); err == nil {
		t.Fatal("expected runVerify to fail on tampered SHA256SUMS")
	}
}
