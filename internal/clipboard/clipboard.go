package clipboard

import (
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	MaxOSC52Bytes = 100 * 1024
	// screenMaxString mirrors legacy GNU screen 4.0.3's MAXSTR (still shipped
	// as /usr/bin/screen on macOS). StringChar stores at most MAXSTR-1 bytes of
	// a DCS string before switching to LIT and printing the remainder as plain
	// text; keep each chunk body <= 252 bytes so body + 4-byte ESC P ... ESC \
	// wrapper stays within 256 bytes.
	screenMaxString    = 256
	screenDCSChunkSize = 252
)

// Multiplexer identifies a terminal multiplexer wrapping the active session
// that requires DCS passthrough for OSC 52 sequences.
type Multiplexer string

const (
	MultiplexerNone   Multiplexer = ""
	MultiplexerTmux   Multiplexer = "tmux"
	MultiplexerScreen Multiplexer = "screen"
)

// ParseMultiplexer normalizes a serialized multiplexer identifier.
func ParseMultiplexer(s string) Multiplexer {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case string(MultiplexerTmux):
		return MultiplexerTmux
	case string(MultiplexerScreen):
		return MultiplexerScreen
	default:
		return MultiplexerNone
	}
}

// DetectMultiplexer inspects environment variables to determine whether the
// current client session is running inside tmux or GNU screen.
//
// When both TMUX and STY are set (one multiplexer nested inside the other),
// the environment does not reliably indicate which is innermost because both
// inherit each other's variables and tmux's default TERM may also be "screen*".
// In that ambiguous case tmux is assumed; nesting GNU screen inside tmux is
// not disambiguated.
func DetectMultiplexer(getenv func(string) string) Multiplexer {
	if getenv == nil {
		return MultiplexerNone
	}
	if strings.TrimSpace(getenv("TMUX")) != "" {
		return MultiplexerTmux
	}
	if strings.TrimSpace(getenv("STY")) != "" {
		return MultiplexerScreen
	}
	term := strings.ToLower(strings.TrimSpace(getenv("TERM")))
	if term == "tmux" || strings.HasPrefix(term, "tmux-") {
		return MultiplexerTmux
	}
	return MultiplexerNone
}

// EncodeOSC52Passthrough returns a DCS-wrapped OSC 52 sequence for tmux or GNU
// screen. It returns "" when s is empty or mux does not require passthrough.
func EncodeOSC52Passthrough(s string, mux Multiplexer) string {
	if s == "" {
		return ""
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(s))
	switch mux {
	case MultiplexerTmux:
		// tmux DCS passthrough doubles every inner ESC (\x1b -> \x1b\x1b).
		// Use BEL (\x07) to terminate the inner OSC 52 cleanly inside the DCS.
		return "\x1bPtmux;\x1b\x1b]52;c;" + encoded + "\x07\x1b\\"
	case MultiplexerScreen:
		// GNU screen strips each DCS wrapper and forwards its body; bodies must
		// stay under screenMaxString-1 bytes, so split into smaller chunks.
		inner := "\x1b]52;c;" + encoded + "\x07"
		var b strings.Builder
		b.Grow(len(inner) + (len(inner)/screenDCSChunkSize+1)*4)
		for i := 0; i < len(inner); i += screenDCSChunkSize {
			end := min(i+screenDCSChunkSize, len(inner))
			b.WriteString("\x1bP")
			b.WriteString(inner[i:end])
			b.WriteString("\x1b\\")
		}
		return b.String()
	default:
		return ""
	}
}

type Clipboard struct {
	mu   sync.Mutex
	Text string
}

// CanOSC52 reports whether s fits within a conservative terminal OSC 52 limit.
func CanOSC52(s string) bool { return len(s) > 0 && len(s) <= MaxOSC52Bytes }

// IsSSHSession reports whether the current process is running inside an SSH
// session where local desktop clipboard helpers (pbcopy/xclip/wl-copy) target
// the remote server rather than the user's client terminal.
func IsSSHSession() bool {
	return os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" || os.Getenv("SSH_CLIENT") != ""
}

// PreferOSC52 reports whether terminal OSC 52 should be emitted alongside or
// instead of local desktop clipboard utilities (e.g. inside an SSH session or
// when no desktop clipboard helper is available).
func PreferOSC52() bool {
	if IsSSHSession() {
		return true
	}
	_, write := commands()
	return len(write) == 0
}

// SupportsOSC52 reports whether a terminal with the given TERM value can safely
// receive best-effort OSC 52 clipboard sequences even when it did not advertise
// feature 52 in Primary Device Attributes (DA1). An empty TERM or legacy/console
// terminal returns false conservatively.
func SupportsOSC52(term string) bool {
	t := strings.ToLower(strings.TrimSpace(term))
	if t == "" {
		return false
	}
	switch t {
	case "dumb", "unknown", "network", "dialup", "linux", "ansi", "pcansi", "sun", "sun-color", "cons25", "vt", "wsvt25", "eterm", "eterm-color":
		return false
	}
	if strings.HasPrefix(t, "linux-") ||
		strings.HasPrefix(t, "ansi-") ||
		strings.HasPrefix(t, "pcansi-") ||
		strings.HasPrefix(t, "sun-") ||
		strings.HasPrefix(t, "cons25") ||
		strings.HasPrefix(t, "wsvt") ||
		strings.HasPrefix(t, "eterm-") ||
		strings.HasSuffix(t, ".linux") ||
		strings.HasSuffix(t, ".dumb") {
		return false
	}
	// Exclude legacy DEC VT terminals (vt52, vt100, vt220, ...) without excluding
	// modern VTE-based terminals such as "vte" or "vte-256color".
	if strings.HasPrefix(t, "vt") && len(t) > 2 && t[2] >= '0' && t[2] <= '9' {
		return false
	}
	return true
}

// SetInternal records s in the process-local clipboard without invoking any
// external helper.
func (c *Clipboard) SetInternal(s string) {
	c.mu.Lock()
	c.Text = s
	c.mu.Unlock()
}

// Internal returns the last text recorded in the process-local clipboard.
func (c *Clipboard) Internal() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Text
}

func commands() (read, write []string) {
	if runtime.GOOS == "darwin" {
		return []string{"pbpaste"}, []string{"pbcopy"}
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if _, e := exec.LookPath("wl-copy"); e == nil {
			return []string{"wl-paste", "--no-newline"}, []string{"wl-copy"}
		}
	}
	if os.Getenv("DISPLAY") != "" {
		if _, e := exec.LookPath("xclip"); e == nil {
			return []string{"xclip", "-selection", "clipboard", "-o"}, []string{"xclip", "-selection", "clipboard"}
		}
		if _, e := exec.LookPath("xsel"); e == nil {
			return []string{"xsel", "--clipboard", "--output"}, []string{"xsel", "--clipboard", "--input"}
		}
	}
	return nil, nil
}
func (c *Clipboard) Write(s string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Text = s
	_, args := commands()
	if len(args) == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Stdin = strings.NewReader(s)
	return cmd.Run() == nil
}
func (c *Clipboard) Read() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	args, _ := commands()
	if len(args) == 0 {
		return c.Text, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	data, e := exec.CommandContext(ctx, args[0], args[1:]...).Output()
	if e != nil {
		return c.Text, false
	}
	c.Text = string(data)
	return c.Text, true
}
