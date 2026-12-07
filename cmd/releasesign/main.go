package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"sunbook/internal/updater"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "Usage: releasesign <keygen|pubkey|sign|verify> [flags]")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		err = runKeygen()
	case "pubkey":
		err = runPubkey(os.Args[2:])
	case "sign":
		err = runSign(os.Args[2:])
	case "verify":
		err = runVerify(os.Args[2:])
	default:
		err = fmt.Errorf("unknown subcommand %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "releasesign:", err)
		os.Exit(1)
	}
}

func runKeygen() error {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	fmt.Printf("PUBLIC_KEY_HEX=%s\n", hex.EncodeToString(pub))
	fmt.Printf("PRIVATE_KEY_SEED_HEX=%s\n", hex.EncodeToString(priv.Seed()))
	return nil
}

func parsePrivateKey(raw string) (ed25519.PrivateKey, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("signing key is empty")
	}
	var decoded []byte
	if b, err := hex.DecodeString(trimmed); err == nil {
		decoded = b
	} else if b, err := base64.StdEncoding.DecodeString(trimmed); err == nil {
		decoded = b
	} else {
		return nil, errors.New("signing key must be hex or base64 encoded Ed25519 seed (32B) or private key (64B)")
	}
	switch len(decoded) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(decoded), nil
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(decoded), nil
	default:
		return nil, fmt.Errorf("unexpected Ed25519 key length %d", len(decoded))
	}
}

func runPubkey(args []string) error {
	fs := flag.NewFlagSet("pubkey", flag.ContinueOnError)
	keyEnv := fs.String("key-env", "SUNBOOK_RELEASE_SIGNING_KEY", "environment variable containing Ed25519 seed/private key")
	if err := fs.Parse(args); err != nil {
		return err
	}
	priv, err := parsePrivateKey(os.Getenv(*keyEnv))
	if err != nil {
		return err
	}
	pub := priv.Public().(ed25519.PublicKey)
	fmt.Println(hex.EncodeToString(pub))
	return nil
}

func runSign(args []string) error {
	fs := flag.NewFlagSet("sign", flag.ContinueOnError)
	keyEnv := fs.String("key-env", "SUNBOOK_RELEASE_SIGNING_KEY", "environment variable containing primary Ed25519 seed/private key")
	cosignKeyEnv := fs.String("cosign-key-env", "", "optional environment variable containing secondary/retiring Ed25519 seed/private key for dual-signed rotation releases")
	inPath := fs.String("input", "", "input SHA256SUMS file path")
	outPath := fs.String("output", "", "output SHA256SUMS.sig file path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *inPath == "" || *outPath == "" {
		return errors.New("--input and --output are required")
	}
	priv, err := parsePrivateKey(os.Getenv(*keyEnv))
	if err != nil {
		return err
	}
	keys := []ed25519.PrivateKey{priv}
	if strings.TrimSpace(*cosignKeyEnv) != "" {
		coPriv, coErr := parsePrivateKey(os.Getenv(strings.TrimSpace(*cosignKeyEnv)))
		if coErr != nil {
			return fmt.Errorf("co-signing key (%s): %w", strings.TrimSpace(*cosignKeyEnv), coErr)
		}
		keys = append(keys, coPriv)
	}
	sums, err := os.ReadFile(*inPath)
	if err != nil {
		return err
	}
	sig, err := updater.SignManifestMulti(keys, sums)
	if err != nil {
		return err
	}
	return os.WriteFile(*outPath, []byte(sig), 0644)
}

func runVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	pubHex := fs.String("pubkey", "", "64-char hex Ed25519 public key")
	inPath := fs.String("input", "", "input SHA256SUMS file path")
	sigPath := fs.String("sig", "", "input SHA256SUMS.sig file path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	pub, err := hex.DecodeString(strings.TrimSpace(*pubHex))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return errors.New("invalid --pubkey (expected 64 hex chars)")
	}
	sums, err := os.ReadFile(*inPath)
	if err != nil {
		return err
	}
	sig, err := os.ReadFile(*sigPath)
	if err != nil {
		return err
	}
	return updater.VerifyManifestSignature(ed25519.PublicKey(pub), sums, sig)
}
