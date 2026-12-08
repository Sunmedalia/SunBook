package terminal

import (
	"fmt"
	"net/url"
	"os"
	stdpath "path"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"

	uv "github.com/charmbracelet/ultraviolet"
)

// Kitty keyboard protocol enhancement flags.
const (
	kittyDisambiguate  = 1 << 0
	kittyReportAllKeys = 1 << 3
)

const maxKittyStackDepth = 16

// KeyEncodingState captures the terminal modes that affect key-to-escape encoding.
type KeyEncodingState struct {
	AppCursorKeys   bool
	KittyFlags      int
	ModifyOtherKeys int
}

type kittyStack struct {
	entries []int
}

func (k *kittyStack) current() int {
	if len(k.entries) == 0 {
		return 0
	}
	return k.entries[len(k.entries)-1]
}

func (k *kittyStack) push(flags int) {
	if flags < 0 {
		flags = 0
	}
	if len(k.entries) >= maxKittyStackDepth {
		copy(k.entries, k.entries[1:])
		k.entries[len(k.entries)-1] = flags
		return
	}
	k.entries = append(k.entries, flags)
}

func (k *kittyStack) pop(n int) {
	if n <= 0 {
		n = 1
	}
	if n >= len(k.entries) {
		k.entries = k.entries[:0]
		return
	}
	k.entries = k.entries[:len(k.entries)-n]
}

func (k *kittyStack) set(flags, mode int) {
	if flags < 0 {
		flags = 0
	}
	if mode == 0 {
		mode = 1
	}
	if len(k.entries) == 0 {
		switch mode {
		case 1, 2:
			k.entries = append(k.entries, flags)
		case 3:
			k.entries = append(k.entries, 0)
		}
		return
	}
	top := len(k.entries) - 1
	switch mode {
	case 1:
		k.entries[top] = flags
	case 2:
		k.entries[top] |= flags
	case 3:
		k.entries[top] &^= flags
	}
}

func (k *kittyStack) reset() {
	k.entries = k.entries[:0]
}

// xtermModParam computes the standard XTerm/CSI-u modifier parameter:
// 1 + shift(1) + alt(2) + ctrl(4). Returns 1 when no modifiers are set.
func xtermModParam(mod uv.KeyMod) int {
	bits := 0
	if mod&uv.ModShift != 0 {
		bits |= 1
	}
	if mod&uv.ModAlt != 0 {
		bits |= 2
	}
	if mod&uv.ModCtrl != 0 {
		bits |= 4
	}
	return 1 + bits
}

// EncodeKey translates an ultraviolet Key into the terminal input escape sequence,
// honoring application cursor keys, XTerm modifier parameters, modifyOtherKeys,
// and Kitty keyboard protocol disambiguation flags.
func EncodeKey(k uv.Key, st KeyEncodingState) string {
	mod := k.Mod & (uv.ModShift | uv.ModAlt | uv.ModCtrl)
	modParam := xtermModParam(mod)
	kittyDisambig := st.KittyFlags&kittyDisambiguate != 0
	kittyAll := st.KittyFlags&kittyReportAllKeys != 0

	// Arrows & Home/End
	switch k.Code {
	case uv.KeyUp, uv.KeyDown, uv.KeyRight, uv.KeyLeft, uv.KeyHome, uv.KeyEnd:
		var final byte
		switch k.Code {
		case uv.KeyUp:
			final = 'A'
		case uv.KeyDown:
			final = 'B'
		case uv.KeyRight:
			final = 'C'
		case uv.KeyLeft:
			final = 'D'
		case uv.KeyHome:
			final = 'H'
		case uv.KeyEnd:
			final = 'F'
		}
		if mod == 0 {
			if st.AppCursorKeys {
				return "\x1bO" + string(final)
			}
			return "\x1b[" + string(final)
		}
		return fmt.Sprintf("\x1b[1;%d%c", modParam, final)
	}

	// Tilde-encoded navigation keys
	switch k.Code {
	case uv.KeyInsert, uv.KeyDelete, uv.KeyPgUp, uv.KeyPgDown:
		var num int
		switch k.Code {
		case uv.KeyInsert:
			num = 2
		case uv.KeyDelete:
			num = 3
		case uv.KeyPgUp:
			num = 5
		case uv.KeyPgDown:
			num = 6
		}
		if mod == 0 {
			return fmt.Sprintf("\x1b[%d~", num)
		}
		return fmt.Sprintf("\x1b[%d;%d~", num, modParam)
	}

	// Function keys F1..F12
	if k.Code >= uv.KeyF1 && k.Code <= uv.KeyF12 {
		return encodeFunctionKey(k.Code, modParam)
	}

	// Functional keys with special legacy vs Kitty / modifyOtherKeys behavior
	switch k.Code {
	case uv.KeyEnter:
		if mod == 0 {
			if kittyAll {
				return "\x1b[13u"
			}
			return "\r"
		}
		if kittyDisambig || kittyAll {
			return fmt.Sprintf("\x1b[13;%du", modParam)
		}
		if st.ModifyOtherKeys >= 2 {
			return fmt.Sprintf("\x1b[27;%d;13~", modParam)
		}
		if mod&uv.ModAlt != 0 {
			if mod&uv.ModCtrl != 0 {
				return "\x1b\n"
			}
			return "\x1b\r"
		}
		if mod&uv.ModCtrl != 0 {
			return "\n"
		}
		return "\r"

	case uv.KeyTab:
		if mod == 0 {
			if kittyAll {
				return "\x1b[9u"
			}
			return "\t"
		}
		if kittyDisambig || kittyAll {
			return fmt.Sprintf("\x1b[9;%du", modParam)
		}
		if mod == uv.ModShift {
			return "\x1b[Z"
		}
		if st.ModifyOtherKeys >= 2 {
			return fmt.Sprintf("\x1b[27;%d;9~", modParam)
		}
		if mod&uv.ModAlt != 0 {
			if mod&uv.ModShift != 0 {
				return "\x1b\x1b[Z"
			}
			return "\x1b\t"
		}
		return "\t"

	case uv.KeyBackspace:
		if mod == 0 {
			if kittyAll {
				return "\x1b[127u"
			}
			return "\x7f"
		}
		if kittyDisambig || kittyAll {
			return fmt.Sprintf("\x1b[127;%du", modParam)
		}
		if st.ModifyOtherKeys >= 2 {
			return fmt.Sprintf("\x1b[27;%d;127~", modParam)
		}
		if mod&uv.ModAlt != 0 {
			if mod&uv.ModCtrl != 0 {
				return "\x1b\x08"
			}
			return "\x1b\x7f"
		}
		if mod&uv.ModCtrl != 0 {
			return "\x08"
		}
		return "\x7f"

	case uv.KeyEscape:
		if kittyDisambig || kittyAll {
			if mod == 0 {
				return "\x1b[27u"
			}
			return fmt.Sprintf("\x1b[27;%du", modParam)
		}
		if mod&uv.ModAlt != 0 {
			return "\x1b\x1b"
		}
		return "\x1b"
	}

	// Ctrl and/or Alt modified rune keys
	if mod&(uv.ModCtrl|uv.ModAlt) != 0 {
		code := k.Code
		if code == 0 && k.Text != "" {
			for _, r := range k.Text {
				code = r
				break
			}
		}
		if code >= 'A' && code <= 'Z' && mod&uv.ModCtrl != 0 {
			code = unicode.ToLower(code)
		}
		if kittyDisambig || kittyAll {
			kittyCode := code
			kittyMod := mod
			if kittyCode >= 'A' && kittyCode <= 'Z' {
				kittyCode = unicode.ToLower(kittyCode)
				if kittyMod&uv.ModCtrl == 0 {
					kittyMod |= uv.ModShift
				}
			}
			if kittyCode > 0 && kittyCode < 0x110000 {
				return fmt.Sprintf("\x1b[%d;%du", kittyCode, xtermModParam(kittyMod))
			}
		}
		if mod&uv.ModCtrl != 0 {
			if ctrlByte, ok := legacyCtrlByte(code); ok {
				if mod&uv.ModAlt != 0 {
					return "\x1b" + string(ctrlByte)
				}
				return string(ctrlByte)
			}
			if st.ModifyOtherKeys >= 2 && code >= 32 && code < 127 {
				return fmt.Sprintf("\x1b[27;%d;%d~", modParam, code)
			}
			return ""
		}
		// Alt without Ctrl: send ESC prefix before resolved text or rune.
		if k.Text != "" {
			if mod&uv.ModShift != 0 && len(k.Text) == 1 && k.Text[0] >= 'a' && k.Text[0] <= 'z' {
				return "\x1b" + strings.ToUpper(k.Text)
			}
			return "\x1b" + k.Text
		}
		if code > 0 {
			if mod&uv.ModShift != 0 && code >= 'a' && code <= 'z' {
				code = unicode.ToUpper(code)
			}
			return "\x1b" + string(code)
		}
		return ""
	}

	// Plain or shifted printable text (UTF-8, IME, symbols, uppercase letters).
	if k.Text != "" {
		return k.Text
	}
	if k.Code > 0 && k.Code < uv.KeyExtended {
		return string(k.Code)
	}
	return ""
}

func encodeFunctionKey(code rune, modParam int) string {
	switch code {
	case uv.KeyF1:
		if modParam == 1 {
			return "\x1bOP"
		}
		return fmt.Sprintf("\x1b[1;%dP", modParam)
	case uv.KeyF2:
		if modParam == 1 {
			return "\x1bOQ"
		}
		return fmt.Sprintf("\x1b[1;%dQ", modParam)
	case uv.KeyF3:
		if modParam == 1 {
			return "\x1bOR"
		}
		return fmt.Sprintf("\x1b[1;%dR", modParam)
	case uv.KeyF4:
		if modParam == 1 {
			return "\x1bOS"
		}
		return fmt.Sprintf("\x1b[1;%dS", modParam)
	}
	var num int
	switch code {
	case uv.KeyF5:
		num = 15
	case uv.KeyF6:
		num = 17
	case uv.KeyF7:
		num = 18
	case uv.KeyF8:
		num = 19
	case uv.KeyF9:
		num = 20
	case uv.KeyF10:
		num = 21
	case uv.KeyF11:
		num = 23
	case uv.KeyF12:
		num = 24
	default:
		return ""
	}
	if modParam == 1 {
		return fmt.Sprintf("\x1b[%d~", num)
	}
	return fmt.Sprintf("\x1b[%d;%d~", num, modParam)
}

func legacyCtrlByte(code rune) (byte, bool) {
	if code >= 'a' && code <= 'z' {
		return byte(code-'a') + 1, true
	}
	if code >= 'A' && code <= 'Z' {
		return byte(code-'A') + 1, true
	}
	switch code {
	case ' ', '@', '2':
		return 0x00, true
	case '[', '3':
		return 0x1b, true
	case '\\', '4':
		return 0x1c, true
	case ']', '5':
		return 0x1d, true
	case '^', '6':
		return 0x1e, true
	case '_', '-', '/', '7':
		return 0x1f, true
	case '?', '8':
		return 0x7f, true
	}
	return 0, false
}

// ParseOSC7Path parses an OSC 7 working directory payload (typically a file://
// URI) and returns a cleaned local absolute path for the current runtime OS.
// Remote hosts and malformed values return an empty string.
func ParseOSC7Path(raw string) string {
	return ParseOSC7PathForOS(raw, runtime.GOOS)
}

// ParseOSC7PathForOS parses an OSC 7 working directory payload or file: URI
// using the path semantics of goos ("windows" vs POSIX). Empty goos defaults
// to runtime.GOOS.
func ParseOSC7PathForOS(raw, goos string) string {
	return parseOSC7PathForTarget(raw, goos, "")
}

func parseOSC7PathForTarget(raw, goos, targetHost string) string {
	if goos == "" {
		goos = runtime.GOOS
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(raw), "file:") {
		u, err := url.Parse(raw)
		if err != nil || !strings.EqualFold(u.Scheme, "file") {
			return ""
		}
		if !isAllowedOSC7Host(u.Host, targetHost) {
			return ""
		}
		p := u.Path
		if goos == "windows" {
			return normalizeWindowsFileURIPath(p)
		}
		if !stdpath.IsAbs(p) {
			return ""
		}
		return stdpath.Clean(p)
	}
	if goos == "windows" {
		if isWindowsDrivePath(raw) || strings.HasPrefix(raw, `\\`) {
			return cleanWindowsPath(raw)
		}
		return ""
	}
	if stdpath.IsAbs(raw) {
		return stdpath.Clean(raw)
	}
	return ""
}

func isWindowsDrivePath(p string) bool {
	if len(p) < 3 {
		return false
	}
	c := p[0]
	return ((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) && p[1] == ':' && (p[2] == '/' || p[2] == '\\')
}

func normalizeWindowsFileURIPath(p string) string {
	if len(p) >= 4 && p[0] == '/' && isWindowsDrivePath(p[1:]) {
		p = p[1:]
	} else if len(p) == 3 && p[0] == '/' && ((p[1] >= 'A' && p[1] <= 'Z') || (p[1] >= 'a' && p[1] <= 'z')) && p[2] == ':' {
		p = p[1:] + "/"
	}
	if !isWindowsDrivePath(p) {
		return ""
	}
	return cleanWindowsPath(p)
}

func cleanWindowsPath(p string) string {
	if runtime.GOOS == "windows" {
		return filepath.Clean(filepath.FromSlash(p))
	}
	// Deterministic backslash normalization for cross-OS unit tests on Unix.
	s := strings.ReplaceAll(p, "/", `\`)
	for strings.Contains(s, `\\`) && !strings.HasPrefix(s, `\\`) {
		s = strings.ReplaceAll(s, `\\`, `\`)
	}
	if len(s) > 3 {
		s = strings.TrimRight(s, `\`)
	}
	return s
}

func isAllowedOSC7Host(host, targetHost string) bool {
	if isLocalOSC7Host(host) {
		return true
	}
	if targetHost == "" {
		return false
	}
	if strings.EqualFold(host, targetHost) {
		return true
	}
	shortTarget, _, _ := strings.Cut(targetHost, ".")
	shortHost, _, _ := strings.Cut(host, ".")
	return shortTarget != "" && strings.EqualFold(shortHost, shortTarget)
}

func isLocalOSC7Host(host string) bool {
	if host == "" || strings.EqualFold(host, "localhost") {
		return true
	}
	local, err := os.Hostname()
	if err != nil || local == "" {
		return false
	}
	if strings.EqualFold(host, local) {
		return true
	}
	// Strip domain suffix comparison (e.g. "host" vs "host.local").
	shortLocal, _, _ := strings.Cut(local, ".")
	shortHost, _, _ := strings.Cut(host, ".")
	return shortLocal != "" && strings.EqualFold(shortHost, shortLocal)
}
