package updater

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const (
	manifestSignatureDomain = "sunbook-release-sha256sums-v1\n"
	maxSignaturesPerFile    = 8
)

// defaultReleasePublicKeyHex optionally pins the primary 32-byte Ed25519
// release signing public key (64 hex chars). It is embedded at release build
// time from scripts/release_signing.json via:
//
//	-ldflags "-X sunbook/internal/updater.defaultReleasePublicKeyHex=..."
var defaultReleasePublicKeyHex = ""

// defaultAdditionalReleasePublicKeysHex optionally pins comma-separated
// additional 64-char hex Ed25519 public keys accepted during zero-downtime key
// rotation transition releases.
var defaultAdditionalReleasePublicKeysHex = ""

// ErrUntrustedManifest indicates SHA256SUMS could not be authenticated either
// directly from GitHub HTTPS or via a verified SunBook release signature.
var ErrUntrustedManifest = errors.New("untrusted release manifest")

// SignManifest creates a base64-encoded Ed25519 signature over the
// domain-separated SHA256SUMS manifest bytes.
func SignManifest(privateKey ed25519.PrivateKey, sumsBytes []byte) (string, error) {
	return SignManifestMulti([]ed25519.PrivateKey{privateKey}, sumsBytes)
}

// SignManifestMulti creates a newline-delimited SHA256SUMS.sig payload signed
// by one or more Ed25519 private keys (used for dual-signing during key
// rotation windows so older clients that skipped a transition release can
// still verify the latest manifest).
func SignManifestMulti(privateKeys []ed25519.PrivateKey, sumsBytes []byte) (string, error) {
	if len(privateKeys) == 0 {
		return "", errors.New("at least one Ed25519 private key is required")
	}
	if len(privateKeys) > maxSignaturesPerFile {
		return "", fmt.Errorf("too many signing keys (%d > %d)", len(privateKeys), maxSignaturesPerFile)
	}
	payload := manifestSigningPayload(sumsBytes)
	var b strings.Builder
	seen := make(map[string]struct{}, len(privateKeys))
	for _, priv := range privateKeys {
		if len(priv) != ed25519.PrivateKeySize {
			return "", fmt.Errorf("invalid Ed25519 private key length %d", len(priv))
		}
		sig := ed25519.Sign(priv, payload)
		encoded := base64.StdEncoding.EncodeToString(sig)
		if _, dup := seen[encoded]; dup {
			continue
		}
		seen[encoded] = struct{}{}
		b.WriteString(encoded)
		b.WriteByte('\n')
	}
	return b.String(), nil
}

// VerifyManifestSignature checks a SHA256SUMS.sig file (one or more base64 or
// hex encoded 64-byte Ed25519 signatures, one per line) against pubKey and
// sumsBytes.
func VerifyManifestSignature(pubKey ed25519.PublicKey, sumsBytes, sigBytes []byte) error {
	return VerifyManifestSignatureAny([]ed25519.PublicKey{pubKey}, sumsBytes, sigBytes)
}

// VerifyManifestSignatureAny checks a SHA256SUMS.sig file (single or
// multi-signature, one per non-empty line) against one or more trusted Ed25519
// public keys. It succeeds if any trusted public key verifies any decoded
// signature over sumsBytes, while rejecting malformed or excessive signature
// lines.
func VerifyManifestSignatureAny(pubKeys []ed25519.PublicKey, sumsBytes, sigBytes []byte) error {
	if len(pubKeys) == 0 {
		return errors.New("no Ed25519 release public keys configured")
	}
	for _, pubKey := range pubKeys {
		if len(pubKey) != ed25519.PublicKeySize {
			return errors.New("invalid Ed25519 release public key")
		}
	}
	sigs, err := decodeSignatures(sigBytes)
	if err != nil {
		return err
	}
	payload := manifestSigningPayload(sumsBytes)
	for _, pubKey := range pubKeys {
		for _, sig := range sigs {
			if ed25519.Verify(pubKey, payload, sig) {
				return nil
			}
		}
	}
	return errors.New("Ed25519 signature verification failed")
}

func manifestSigningPayload(sumsBytes []byte) []byte {
	payload := make([]byte, 0, len(manifestSignatureDomain)+len(sumsBytes))
	payload = append(payload, manifestSignatureDomain...)
	payload = append(payload, sumsBytes...)
	return payload
}

func decodeSignatures(raw []byte) ([][]byte, error) {
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	var sigs [][]byte
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if len(sigs) >= maxSignaturesPerFile {
			return nil, fmt.Errorf("too many signatures in release signature file (max %d)", maxSignaturesPerFile)
		}
		sig, err := decodeSingleSignature(line)
		if err != nil {
			return nil, err
		}
		sigs = append(sigs, sig)
	}
	if len(sigs) == 0 {
		return nil, errors.New("empty release signature")
	}
	return sigs, nil
}

func decodeSingleSignature(trimmed string) ([]byte, error) {
	if trimmed == "" {
		return nil, errors.New("empty release signature")
	}
	if len(trimmed) == ed25519.SignatureSize*2 {
		if b, err := hex.DecodeString(trimmed); err == nil && len(b) == ed25519.SignatureSize {
			return b, nil
		}
	}
	if b, err := base64.StdEncoding.DecodeString(trimmed); err == nil && len(b) == ed25519.SignatureSize {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(trimmed); err == nil && len(b) == ed25519.SignatureSize {
		return b, nil
	}
	return nil, errors.New("malformed Ed25519 release signature")
}

func decodePublicKeyHex(rawHex string) (ed25519.PublicKey, error) {
	b, err := hex.DecodeString(strings.TrimSpace(rawHex))
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("invalid embedded release public key")
	}
	return ed25519.PublicKey(b), nil
}

func (u Updater) effectiveReleasePublicKeys() ([]ed25519.PublicKey, error) {
	if len(u.ReleasePublicKey) > 0 || len(u.AdditionalReleasePublicKeys) > 0 {
		var keys []ed25519.PublicKey
		seen := make(map[string]struct{})
		addKey := func(k ed25519.PublicKey) error {
			if len(k) != ed25519.PublicKeySize {
				return fmt.Errorf("invalid configured release public key length %d", len(k))
			}
			id := string(k)
			if _, dup := seen[id]; dup {
				return nil
			}
			seen[id] = struct{}{}
			keys = append(keys, k)
			return nil
		}
		if len(u.ReleasePublicKey) > 0 {
			if err := addKey(u.ReleasePublicKey); err != nil {
				return nil, err
			}
		}
		for _, k := range u.AdditionalReleasePublicKeys {
			if err := addKey(k); err != nil {
				return nil, err
			}
		}
		return keys, nil
	}

	rawPrimary := strings.TrimSpace(defaultReleasePublicKeyHex)
	rawExtra := strings.TrimSpace(defaultAdditionalReleasePublicKeysHex)
	if rawPrimary == "" {
		if rawExtra != "" {
			return nil, errors.New("invalid embedded release public keys: additional keys configured without primary key")
		}
		return nil, nil
	}

	primary, err := decodePublicKeyHex(rawPrimary)
	if err != nil {
		return nil, err
	}
	keys := []ed25519.PublicKey{primary}
	seen := map[string]struct{}{string(primary): {}}
	if rawExtra != "" {
		for _, part := range strings.Split(rawExtra, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			k, err := decodePublicKeyHex(part)
			if err != nil {
				return nil, err
			}
			if _, dup := seen[string(k)]; dup {
				continue
			}
			seen[string(k)] = struct{}{}
			keys = append(keys, k)
		}
	}
	return keys, nil
}
