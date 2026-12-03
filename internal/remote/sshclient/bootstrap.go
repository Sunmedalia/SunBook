// Package sshclient manages OpenSSH connections, VS Code-style remote
// SunBook server bootstrap/deployment, multiplexed RPC transport, automatic
// reconnection, and the workspace.Backend implementation for remote hosts.
package sshclient

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	releaseBaseURL = "https://github.com/Sunmedalia/SunBook/releases/download"
	ghProxyPrefix  = "https://gh-proxy.com/"
)

var (
	validBuildIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	validVersionRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
)

type bootstrapParams struct {
	Nonce          string
	BuildID        string
	ReleaseVersion string // empty for non-release dev builds
	DownloadMode   string // auto | local | remote | off
	UseGHProxy     bool
	IdleTimeoutSec int
	StartServer    bool
}

type bootstrapResult struct {
	Status  string // READY | NEED_UPLOAD | ERROR
	Error   string
	OS      string
	Arch    string
	Home    string
	Shell   string
	BinDir  string
	Bin     string
	Socket  string
	Token   string
	PID     int
	LogFile string
}

func randomNonce() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:6])
}

// resolveSocketShellSnippet computes RUN_DIR, CANON_HOME, HOME_HASH, SOCK,
// SHORT_RUN, FALLBACK_TMP_SOCK, TOK, PIDF, and LOGF identically in both the
// bootstrap and kill scripts so long HOME/TMPDIR fallback sockets stay isolated
// per canonical remote home and are cleaned up with the same path calculation.
const resolveSocketShellSnippet = `
CANON_HOME=$(cd "$HOME_DIR" 2>/dev/null && pwd -P 2>/dev/null || printf '%s' "$HOME_DIR")
RUN_DIR="$HOME_DIR/.sunbook-server/run"
hash_home() {
  if command -v sha256sum >/dev/null 2>&1; then
    printf '%s' "$1" | sha256sum | awk '{print substr($1, 1, 12)}'
  elif command -v shasum >/dev/null 2>&1; then
    printf '%s' "$1" | shasum -a 256 | awk '{print substr($1, 1, 12)}'
  elif command -v cksum >/dev/null 2>&1; then
    printf '%s' "$1" | cksum | awk '{printf "%s-%s", $1, $2}'
  else
    printf '0'
  fi
}
HOME_HASH=$(hash_home "$CANON_HOME")
UID_NUM=$(id -u 2>/dev/null || echo 0)
SOCK="$RUN_DIR/s-${BUILD_HASH}.sock"
SHORT_RUN=""
FALLBACK_TMP_SOCK="/tmp/sb-srv-${UID_NUM}/s-${HOME_HASH}-${BUILD_HASH}.sock"
if [ "${#SOCK}" -gt 90 ]; then
  TMP_BASE="${TMPDIR:-/tmp}"
  TMP_BASE="${TMP_BASE%/}"
  [ -n "$TMP_BASE" ] || TMP_BASE="/tmp"
  SHORT_RUN="${TMP_BASE}/sb-srv-${UID_NUM}"
  CAND="${SHORT_RUN}/s-${HOME_HASH}-${BUILD_HASH}.sock"
  if [ "${#CAND}" -gt 90 ]; then
    SHORT_RUN="/tmp/sb-srv-${UID_NUM}"
    CAND="$FALLBACK_TMP_SOCK"
  fi
  SOCK="$CAND"
fi
TOK="$RUN_DIR/s-${BUILD_HASH}.token"
PIDF="$RUN_DIR/s-${BUILD_HASH}.pid"
LOGF="$RUN_DIR/s-${BUILD_HASH}.log"
`

func buildBootstrapScript(p bootstrapParams) (string, error) {
	if !validBuildIDRe.MatchString(p.BuildID) {
		return "", fmt.Errorf("invalid server build ID %q", p.BuildID)
	}
	if p.ReleaseVersion != "" && !validVersionRe.MatchString(p.ReleaseVersion) {
		return "", fmt.Errorf("invalid release version %q", p.ReleaseVersion)
	}
	if p.Nonce == "" {
		p.Nonce = randomNonce()
	}
	if p.IdleTimeoutSec <= 0 {
		p.IdleTimeoutSec = 1800
	}
	dlBase := releaseBaseURL
	if p.UseGHProxy {
		dlBase = ghProxyPrefix + dlBase
	}
	startFlag := "1"
	if !p.StartServer {
		startFlag = "0"
	}

	// Pure POSIX /bin/sh bootstrap script modeled after VS Code Remote-SSH:
	// detects OS/Arch, acquires a portable mkdir lock, checks/downloads/verifies
	// ~/.sunbook-server/bin/<buildID>/sunbook, and starts or reuses the daemon.
	var b strings.Builder
	b.WriteString("set -u\n")
	fmt.Fprintf(&b, "NONCE=%s\n", shellQuote(p.Nonce))
	fmt.Fprintf(&b, "BUILD_ID=%s\n", shellQuote(p.BuildID))
	fmt.Fprintf(&b, "BUILD_HASH=%s\n", shellQuote(shortHash(p.BuildID)))
	fmt.Fprintf(&b, "REL_VER=%s\n", shellQuote(p.ReleaseVersion))
	fmt.Fprintf(&b, "DL_MODE=%s\n", shellQuote(p.DownloadMode))
	fmt.Fprintf(&b, "DL_BASE=%s\n", shellQuote(dlBase))
	fmt.Fprintf(&b, "IDLE_SEC=%d\n", p.IdleTimeoutSec)
	fmt.Fprintf(&b, "START_SRV=%s\n", startFlag)

	b.WriteString(`
emit_begin() { printf 'SUNBOOK_BOOTSTRAP_BEGIN_%s\n' "$NONCE"; }
emit_end()   { printf 'SUNBOOK_BOOTSTRAP_END_%s\n' "$NONCE"; }
fail() {
  emit_begin
  printf 'STATUS=ERROR\n'
  printf 'ERROR=%s\n' "$1"
  emit_end
  exit 0
}

RAW_OS=$(uname -s 2>/dev/null || echo unknown)
case "$RAW_OS" in
  Linux)  OS=linux ;;
  Darwin) OS=darwin ;;
  *)      fail "unsupported remote OS: $RAW_OS" ;;
esac

RAW_ARCH=$(uname -m 2>/dev/null || echo unknown)
case "$RAW_ARCH" in
  x86_64|amd64)  ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *)             fail "unsupported remote architecture: $RAW_ARCH" ;;
esac

HOME_DIR="${HOME:-$(eval echo ~ 2>/dev/null || pwd)}"
USER_SHELL="${SHELL:-/bin/sh}"
BASE="$HOME_DIR/.sunbook-server"
BIN_DIR="$BASE/bin/$BUILD_ID"
BIN="$BIN_DIR/sunbook"
RUN_DIR="$BASE/run"
LOCK_ROOT="$BASE/locks"
LOCK_DIR="$LOCK_ROOT/$BUILD_ID.lock"

mkdir -p "$BASE/bin" "$RUN_DIR" "$LOCK_ROOT" "$BASE/tmp" || fail "cannot create $BASE"
chmod 700 "$RUN_DIR" "$LOCK_ROOT" "$BASE/tmp" 2>/dev/null || true

# Portable POSIX mkdir lock with stale-lock recovery.
LOCK_ACQUIRED=0
cleanup() {
  if [ "$LOCK_ACQUIRED" -eq 1 ]; then
    rm -rf "$LOCK_DIR" 2>/dev/null || true
  fi
}
trap cleanup EXIT INT TERM

i=0
while ! mkdir "$LOCK_DIR" 2>/dev/null; do
  if [ -f "$LOCK_DIR/pid" ]; then
    LPID=$(cat "$LOCK_DIR/pid" 2>/dev/null || true)
    if [ -n "$LPID" ] && ! kill -0 "$LPID" 2>/dev/null; then
      rm -rf "$LOCK_DIR" 2>/dev/null || true
      continue
    fi
  fi
  i=$((i + 1))
  if [ "$i" -ge 150 ]; then
    rm -rf "$LOCK_DIR" 2>/dev/null || true
    mkdir "$LOCK_DIR" 2>/dev/null || fail "timed out waiting for install lock"
    break
  fi
  sleep 0.2
done
LOCK_ACQUIRED=1
printf '%s\n' "$$" > "$LOCK_DIR/pid" 2>/dev/null || true

bin_valid() {
  [ -x "$BIN" ] || return 1
  GOT=$("$BIN" --server-id 2>/dev/null || true)
  [ "$GOT" = "$BUILD_ID" ]
}

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    return 1
  fi
}

download_url() {
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --connect-timeout 15 --max-time 120 -o "$2" "$1"
  elif command -v wget >/dev/null 2>&1; then
    wget -q -T 30 -O "$2" "$1"
  else
    return 127
  fi
}

if ! bin_valid; then
  if [ "$DL_MODE" = "auto" ] || [ "$DL_MODE" = "remote" ]; then
    if [ -n "$REL_VER" ]; then
      ARCHIVE="sunbook_${REL_VER}_${OS}_${ARCH}.tar.gz"
      URL_ARCHIVE="${DL_BASE}/v${REL_VER}/${ARCHIVE}"
      URL_SUMS="${DL_BASE}/v${REL_VER}/SHA256SUMS"
      TMPD=$(mktemp -d "$BASE/tmp/dl.XXXXXX" 2>/dev/null || echo "$BASE/tmp/dl.$$")
      mkdir -p "$TMPD"
      if download_url "$URL_SUMS" "$TMPD/SHA256SUMS" && download_url "$URL_ARCHIVE" "$TMPD/$ARCHIVE"; then
        EXPECTED=$(awk -v f="$ARCHIVE" '$2 == f || $2 == ("*" f) {print $1; exit}' "$TMPD/SHA256SUMS")
        ACTUAL=$(sha256_file "$TMPD/$ARCHIVE" 2>/dev/null || true)
        if [ -n "$EXPECTED" ] && [ "$EXPECTED" = "$ACTUAL" ]; then
          if tar -xzf "$TMPD/$ARCHIVE" -C "$TMPD" sunbook 2>/dev/null; then
            chmod 755 "$TMPD/sunbook" 2>/dev/null || true
            mkdir -p "$BIN_DIR"
            mv -f "$TMPD/sunbook" "$BIN"
          fi
        fi
      fi
      rm -rf "$TMPD" 2>/dev/null || true
    fi
  fi
fi

if ! bin_valid; then
  if [ "$DL_MODE" = "off" ]; then
    fail "sunbook server ($BUILD_ID) not found at $BIN and serverDownload=off"
  fi
  if [ "$DL_MODE" = "remote" ]; then
    fail "remote download of sunbook server ($BUILD_ID for $OS/$ARCH) failed"
  fi
  emit_begin
  printf 'STATUS=NEED_UPLOAD\n'
  printf 'OS=%s\n' "$OS"
  printf 'ARCH=%s\n' "$ARCH"
  printf 'HOME=%s\n' "$HOME_DIR"
  printf 'SHELL=%s\n' "$USER_SHELL"
  printf 'BIN_DIR=%s\n' "$BIN_DIR"
  printf 'BIN=%s\n' "$BIN"
  emit_end
  exit 0
fi

# Choose a Unix socket path safely under the ~104-byte sun_path limit.
` + resolveSocketShellSnippet + `
if [ -n "$SHORT_RUN" ]; then
  mkdir -p "$SHORT_RUN" || fail "cannot create $SHORT_RUN"
  chmod 700 "$SHORT_RUN" 2>/dev/null || true
fi

if [ "$START_SRV" = "1" ]; then
  ALIVE=0
  if [ -S "$SOCK" ] && [ -s "$TOK" ]; then
    if "$BIN" --server-ping --socket "$SOCK" >/dev/null 2>&1; then
      ALIVE=1
    fi
  fi
  if [ "$ALIVE" -eq 0 ]; then
    rm -f "$SOCK" "$TOK" "$PIDF" 2>/dev/null || true
    nohup "$BIN" --server --socket "$SOCK" --token-file "$TOK" --pid-file "$PIDF" --idle-timeout "${IDLE_SEC}s" >> "$LOGF" 2>&1 </dev/null &
    w=0
    while [ "$w" -lt 50 ]; do
      if [ -S "$SOCK" ] && [ -s "$TOK" ] && "$BIN" --server-ping --socket "$SOCK" >/dev/null 2>&1; then
        ALIVE=1
        break
      fi
      w=$((w + 1))
      sleep 0.1
    done
    if [ "$ALIVE" -eq 0 ]; then
      TAIL=$(tail -n 5 "$LOGF" 2>/dev/null | tr '\n' ' ' || true)
      fail "remote server failed to start: $TAIL"
    fi
  fi
fi

TOKEN_VAL=$(cat "$TOK" 2>/dev/null | tr -d '\r\n' || true)
PID_VAL=$(cat "$PIDF" 2>/dev/null | tr -d '\r\n' || true)

emit_begin
printf 'STATUS=READY\n'
printf 'OS=%s\n' "$OS"
printf 'ARCH=%s\n' "$ARCH"
printf 'HOME=%s\n' "$HOME_DIR"
printf 'SHELL=%s\n' "$USER_SHELL"
printf 'BIN_DIR=%s\n' "$BIN_DIR"
printf 'BIN=%s\n' "$BIN"
printf 'SOCKET=%s\n' "$SOCK"
printf 'TOKEN=%s\n' "$TOKEN_VAL"
printf 'PID=%s\n' "$PID_VAL"
printf 'LOG=%s\n' "$LOGF"
emit_end
`)
	return b.String(), nil
}

func parseBootstrapOutput(raw, nonce string) (bootstrapResult, error) {
	beginMarker := "SUNBOOK_BOOTSTRAP_BEGIN_" + nonce
	endMarker := "SUNBOOK_BOOTSTRAP_END_" + nonce

	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	inBlock := false
	found := false
	var res bootstrapResult

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == beginMarker {
			inBlock = true
			found = true
			continue
		}
		if trimmed == endMarker {
			inBlock = false
			break
		}
		if !inBlock {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.TrimRight(v, "\r")
		switch k {
		case "STATUS":
			res.Status = v
		case "ERROR":
			res.Error = v
		case "OS":
			res.OS = v
		case "ARCH":
			res.Arch = v
		case "HOME":
			res.Home = v
		case "SHELL":
			res.Shell = v
		case "BIN_DIR":
			res.BinDir = v
		case "BIN":
			res.Bin = v
		case "SOCKET":
			res.Socket = v
		case "TOKEN":
			res.Token = v
		case "PID":
			res.PID, _ = strconv.Atoi(v)
		case "LOG":
			res.LogFile = v
		}
	}
	if !found {
		return bootstrapResult{}, errors.New("remote bootstrap output missing sentinel markers")
	}
	if res.Status == "ERROR" {
		if res.Error == "" {
			res.Error = "remote bootstrap failed"
		}
		return res, errors.New(res.Error)
	}
	if res.Status == "" {
		return res, errors.New("remote bootstrap returned empty status")
	}
	return res, nil
}

func buildAttachCommand(remoteBin, remoteSock string) string {
	return fmt.Sprintf("exec %s --server-attach --socket %s", shellQuote(remoteBin), shellQuote(remoteSock))
}

func buildUploadCommand(remoteBinDir, expectedSHA256, buildID string) string {
	// Pass a single complete remote command string to OpenSSH, keeping the
	// /bin/sh -c body free of single quotes, backslashes, newlines, and '!'
	// so any remote login shell (sh/bash/zsh/fish/csh/tcsh) preserves it verbatim.
	const script = `set -eu; BIN_DIR="$1"; EXPECTED="$2"; BUILD_ID="$3"; mkdir -p "$BIN_DIR"; TMP="$BIN_DIR/.sunbook.upload.$$"; cleanup() { rm -f "$TMP"; }; trap cleanup EXIT INT TERM; cat > "$TMP"; if command -v sha256sum >/dev/null 2>&1; then ACTUAL=$(sha256sum "$TMP" | (h=""; read h _ || true; printf "%s" "$h")); elif command -v shasum >/dev/null 2>&1; then ACTUAL=$(shasum -a 256 "$TMP" | (h=""; read h _ || true; printf "%s" "$h")); else ACTUAL="$EXPECTED"; fi; if [ "$ACTUAL" = "$EXPECTED" ]; then :; else echo "uploaded binary SHA-256 mismatch: expected=$EXPECTED actual=$ACTUAL" >&2; exit 1; fi; chmod 755 "$TMP"; GOT=$("$TMP" --server-id 2>/dev/null || true); if [ "$GOT" = "$BUILD_ID" ]; then :; else echo "uploaded binary server-id mismatch: expected=$BUILD_ID actual=$GOT" >&2; exit 1; fi; mv -f "$TMP" "$BIN_DIR/sunbook"; trap - EXIT`
	return fmt.Sprintf("/bin/sh -c %s _ %s %s %s",
		shellQuote(script),
		shellQuote(remoteBinDir),
		shellQuote(expectedSHA256),
		shellQuote(buildID),
	)
}

func buildKillServerScript(buildID string) string {
	var b strings.Builder
	b.WriteString("set -u\n")
	fmt.Fprintf(&b, "BUILD_HASH=%s\n", shellQuote(shortHash(buildID)))
	b.WriteString(`
HOME_DIR="${HOME:-$(eval echo ~ 2>/dev/null || pwd)}"
` + resolveSocketShellSnippet + `
if [ -f "$PIDF" ]; then
  PID=$(cat "$PIDF" 2>/dev/null | tr -d '\r\n' || true)
  if [ -n "$PID" ]; then
    kill "$PID" 2>/dev/null || true
    sleep 0.2
    kill -9 "$PID" 2>/dev/null || true
  fi
fi
rm -f "$PIDF" "$SOCK" "$TOK" "$FALLBACK_TMP_SOCK" 2>/dev/null || true
echo "OK"
`)
	return b.String()
}
