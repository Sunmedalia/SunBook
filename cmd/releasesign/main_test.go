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

func TestReleaseSignCoSignProducesMultiSignatureFile(t *testing.T) {
	pubNew, privNew, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubOld, privOld, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubOther, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_PRIMARY_KEY", hex.EncodeToString(privNew.Seed()))
	t.Setenv("TEST_COSIGN_KEY", hex.EncodeToString(privOld.Seed()))
	t.Setenv("TEST_EMPTY_COSIGN_KEY", "")

	dir := t.TempDir()
	sumsPath := filepath.Join(dir, "SHA256SUMS")
	sigPath := filepath.Join(dir, "SHA256SUMS.sig")
	content := strings.Repeat("b", 64) + "  sunbook_0.5.9_linux_amd64.tar.gz\n"
	if err := os.WriteFile(sumsPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	if err := runSign([]string{
		"--key-env", "TEST_PRIMARY_KEY",
		"--cosign-key-env", "TEST_EMPTY_COSIGN_KEY",
		"--input", sumsPath,
		"--output", sigPath,
	}); err == nil {
		t.Fatal("expected runSign to fail when explicit --cosign-key-env is empty")
	}

	if err := runSign([]string{
		"--key-env", "TEST_PRIMARY_KEY",
		"--cosign-key-env", "TEST_COSIGN_KEY",
		"--input", sumsPath,
		"--output", sigPath,
	}); err != nil {
		t.Fatalf("dual runSign failed: %v", err)
	}
	sigData, err := os.ReadFile(sigPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(sigData)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 signature lines in SHA256SUMS.sig, got %d: %q", len(lines), string(sigData))
	}

	if err := runVerify([]string{"--pubkey", hex.EncodeToString(pubNew), "--input", sumsPath, "--sig", sigPath}); err != nil {
		t.Fatalf("runVerify(new primary key) failed: %v", err)
	}
	if err := runVerify([]string{"--pubkey", hex.EncodeToString(pubOld), "--input", sumsPath, "--sig", sigPath}); err != nil {
		t.Fatalf("runVerify(retiring co-sign key) failed: %v", err)
	}
	if err := runVerify([]string{"--pubkey", hex.EncodeToString(pubOther), "--input", sumsPath, "--sig", sigPath}); err == nil {
		t.Fatal("expected runVerify to fail for unrelated key")
	}
}
