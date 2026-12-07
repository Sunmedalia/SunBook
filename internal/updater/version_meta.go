package updater

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

// embeddedReleaseMeta is stamped into release binaries at build time via:
//
//	-ldflags "-X sunbook/internal/updater.embeddedReleaseMeta=SUNBOOK_BIN_META_V1:<ver>:<buildID>:END_META"
//
// Keeping the default empty ensures dev binaries do not falsely claim a
// release marker, while allowing another running SunBook process to statically
// read an installed release binary's version without executing it.
var embeddedReleaseMeta = ""

var (
	staticMetaVersionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	staticMetaBuildIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// Build the marker delimiters from byte slices at runtime so the scanner's own
// compiled .rodata never contains the literal prefix/suffix sequences.
var (
	staticMetaPrefix = []byte{'S', 'U', 'N', 'B', 'O', 'O', 'K', '_', 'B', 'I', 'N', '_', 'M', 'E', 'T', 'A', '_', 'V', '1', ':'}
	staticMetaSuffix = []byte{':', 'E', 'N', 'D', '_', 'M', 'E', 'T', 'A'}
)

// FormatStaticBinaryMetadata returns the canonical static metadata token
// stamped into release binaries by scripts/package_release.py.
func FormatStaticBinaryMetadata(version, buildID string) string {
	return string(staticMetaPrefix) + strings.TrimPrefix(strings.TrimSpace(version), "v") + ":" + strings.TrimSpace(buildID) + string(staticMetaSuffix)
}

// EmbeddedReleaseMetadata returns the metadata stamped into the currently
// running binary (empty for unstamped dev builds).
func EmbeddedReleaseMetadata() string {
	return embeddedReleaseMeta
}

// EmbeddedReleaseVersion parses and returns the SemVer version from the
// currently running binary's stamped static metadata, if present.
func EmbeddedReleaseVersion() (string, bool) {
	if embeddedReleaseMeta == "" {
		return "", false
	}
	ver, conflict := scanStaticMetaTokens([]byte(embeddedReleaseMeta), "")
	if conflict || ver == "" {
		return "", false
	}
	return ver, true
}

// BinaryIdentity captures the file identity (inode/device, size, modtime, and
// optional SHA-256 digest) of an executable on disk without executing it.
type BinaryIdentity struct {
	info   os.FileInfo
	size   int64
	sha256 string
}

// CaptureBinaryIdentity statically hashes and stats path without executing it.
func CaptureBinaryIdentity(path string) (*BinaryIdentity, error) {
	id, err := captureTargetIdentity(path)
	if err != nil {
		return nil, err
	}
	return &id, nil
}

// Matches reports whether two BinaryIdentity snapshots refer to the same file
// on disk (inode/device, size, and SHA-256 when both digests were captured or
// modification time when comparing against a stat-only startup snapshot).
func (a *BinaryIdentity) Matches(b *BinaryIdentity) bool {
	if a == nil || b == nil {
		return false
	}
	return a.matches(*b)
}

var (
	startupExecutablePath string
	startupExecutableID   *BinaryIdentity
)

func init() {
	// Capture a fast stat-only snapshot of the running binary once before any
	// external upgrade can replace it on disk (avoiding full-binary SHA-256 I/O
	// on normal startup).
	exe, err := os.Executable()
	if err != nil || strings.HasSuffix(exe, " (deleted)") {
		return
	}
	resolved, err := resolveRealFilePath(exe)
	if err != nil {
		return
	}
	if id, err := captureTargetStatIdentity(resolved); err == nil {
		startupExecutablePath = resolved
		startupExecutableID = &id
	}
}

func resolveRealFilePath(exe string) (string, error) {
	resolved, err := evalSymlinksClean(exe)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(resolved)
	if err != nil || !st.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	return resolved, nil
}

// ReadStaticBinaryVersion statically extracts the stamped SunBook release
// version from a binary file on disk without executing it. It returns ("", false, nil)
// when the file does not contain a valid SunBook static metadata marker.
func ReadStaticBinaryVersion(path string) (string, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return "", false, err
	}
	if !st.Mode().IsRegular() {
		return "", false, fmt.Errorf("path %s is not a regular file", path)
	}
	if st.Size() > maxReleaseArchiveBytes {
		return "", false, nil
	}

	// Stream in overlapping chunks so large binaries never need full RAM buffering
	// and markers split across chunk boundaries are still detected cleanly.
	const chunkSize = 256 * 1024
	const overlap = 256
	buf := make([]byte, chunkSize+overlap)
	var foundVersion string
	carry := 0

	for {
		n, readErr := f.Read(buf[carry : carry+chunkSize])
		window := buf[:carry+n]
		if len(window) > 0 {
			ver, conflict := scanStaticMetaTokens(window, foundVersion)
			if conflict {
				return "", false, nil
			}
			if ver != "" {
				foundVersion = ver
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return "", false, readErr
		}
		if len(window) > overlap {
			copy(buf[:overlap], window[len(window)-overlap:])
			carry = overlap
		} else {
			copy(buf[:len(window)], window)
			carry = len(window)
		}
	}
	if foundVersion == "" {
		return "", false, nil
	}
	return foundVersion, true, nil
}

func scanStaticMetaTokens(data []byte, existing string) (version string, conflict bool) {
	version = existing
	offset := 0
	for {
		idx := bytes.Index(data[offset:], staticMetaPrefix)
		if idx < 0 {
			return version, false
		}
		start := offset + idx + len(staticMetaPrefix)
		// Bound marker payload length to avoid false scans across megabytes.
		endLimit := min(len(data), start+128)
		endIdx := bytes.Index(data[start:endLimit], staticMetaSuffix)
		if endIdx < 0 {
			offset = start
			continue
		}
		payload := string(data[start : start+endIdx])
		offset = start + endIdx + len(staticMetaSuffix)
		ver, buildID, ok := strings.Cut(payload, ":")
		if !ok || !staticMetaVersionPattern.MatchString(ver) || !staticMetaBuildIDPattern.MatchString(buildID) {
			continue
		}
		if version == "" {
			version = ver
		} else if version != ver {
			return "", true
		}
	}
}
