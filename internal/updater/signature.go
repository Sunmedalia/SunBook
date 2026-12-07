package updater

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const manifestSignatureDomain = "sunbook-release-sha256sums-v1\n"

// defaultReleasePublicKeyHex optionally pins the 32-byte Ed25519 release
// signing public key (64 hex chars). It can be embedded at build time via
// -ldflags "-X sunbook/internal/updater.defaultReleasePublicKeyHex=..." or set
// once the repository provisions SUNBOOK_RELEASE_SIGNING_KEY.
var defaultReleasePublicKeyHex = ""

// ErrUntrustedManifest indicates SHA256SUMS could not be authenticated either
// directly from GitHub HTTPS or via a verified SunBook release signature.
var ErrUntrustedManifest = errors.New("untrusted release manifest")

// SignManifest creates a base64-encoded Ed25519 signature over the
// domain-separated SHA256SUMS manifest bytes.
func SignManifest(privateKey ed25519.PrivateKey, sumsBytes []byte) (string, error) {
	if len(privateKey) != ed25519.PrivateKeySize {
		return "", fmt.Errorf("invalid Ed25519 private key length %d", len(privateKey))
	}
	payload := manifestSigningPayload(sumsBytes)
	sig := ed25519.Sign(privateKey, payload)
	return base64.StdEncoding.EncodeToString(sig) + "\n", nil
}

// VerifyManifestSignature checks a SHA256SUMS.sig file (base64 or hex encoded
// 64-byte Ed25519 signature) against pubKey and sumsBytes.
func VerifyManifestSignature(pubKey ed25519.PublicKey, sumsBytes, sigBytes []byte) error {
	if len(pubKey) != ed25519.PublicKeySize {
		return errors.New("invalid Ed25519 release public key")
	}
	sig, err := decodeSignature(sigBytes)
	if err != nil {
		return err
	}
	if !ed25519.Verify(pubKey, manifestSigningPayload(sumsBytes), sig) {
		return errors.New("Ed25519 signature verification failed")
	}
	return nil
}

func manifestSigningPayload(sumsBytes []byte) []byte {
	payload := make([]byte, 0, len(manifestSignatureDomain)+len(sumsBytes))
	payload = append(payload, manifestSignatureDomain...)
	payload = append(payload, sumsBytes...)
	return payload
}

func decodeSignature(raw []byte) ([]byte, error) {
	trimmed := strings.TrimSpace(string(raw))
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

func (u Updater) effectiveReleasePublicKey() (ed25519.PublicKey, error) {
	if len(u.ReleasePublicKey) > 0 {
		if len(u.ReleasePublicKey) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("invalid configured release public key length %d", len(u.ReleasePublicKey))
		}
		return u.ReleasePublicKey, nil
	}
	rawHex := strings.TrimSpace(defaultReleasePublicKeyHex)
	if rawHex == "" {
		return nil, nil
	}
	b, err := hex.DecodeString(rawHex)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("invalid embedded release public key")
	}
	return ed25519.PublicKey(b), nil
}
