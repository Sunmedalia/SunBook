package agent

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf16"
)

const (
	maxWin32CmdLineUTF16 = 32767
	maxCmdExeChars       = 8191
)

// cmdBuiltins lists cmd.exe internal commands that cannot be launched directly
// via CreateProcessW and must fall back to cmd.exe /d /s /c.
var cmdBuiltins = map[string]bool{
	"assoc":    true,
	"break":    true,
	"call":     true,
	"cd":       true,
	"chdir":    true,
	"cls":      true,
	"color":    true,
	"copy":     true,
	"date":     true,
	"del":      true,
	"dir":      true,
	"dpath":    true,
	"echo":     true,
	"endlocal": true,
	"erase":    true,
	"exit":     true,
	"for":      true,
	"ftype":    true,
	"goto":     true,
	"if":       true,
	"keys":     true,
	"md":       true,
	"mkdir":    true,
	"mklink":   true,
	"move":     true,
	"path":     true,
	"pause":    true,
	"popd":     true,
	"prompt":   true,
	"pushd":    true,
	"rd":       true,
	"rem":      true,
	"ren":      true,
	"rename":   true,
	"rmdir":    true,
	"set":      true,
	"setlocal": true,
	"shift":    true,
	"start":    true,
	"time":     true,
	"title":    true,
	"type":     true,
	"ver":      true,
	"verify":   true,
	"vol":      true,
}

// ParseDirectCommand reports whether command is a simple single external
// invocation that can be launched directly via CreateProcessW on Windows
// without spawning cmd.exe.
//
// Any shell metacharacter, single-quoted argument, cmd %VAR% expansion,
// control character, env assignment prefix, or cmd.exe built-in causes it to
// return ok=false so the caller conservatively falls back to cmd.exe /d /s /c.
func ParseDirectCommand(command string) (prog string, args []string, ok bool) {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return "", nil, false
	}
	// Reject newlines, NULs, cmd expansion/escape operators, single quotes
	// (cmd.exe passes single quotes literally, unlike POSIX shells), and
	// backticks anywhere in the command line.
	if strings.ContainsAny(trimmed, "\r\n\x00%^!'`") {
		return "", nil, false
	}

	var tokens []string
	var cur strings.Builder
	inQuote := false
	hasToken := false

	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if inQuote {
			switch c {
			case '\\':
				// Handle Windows/C-runtime style backslash escaping before '"'.
				bs := 1
				for i+1 < len(trimmed) && trimmed[i+1] == '\\' {
					bs++
					i++
				}
				if i+1 < len(trimmed) && trimmed[i+1] == '"' {
					for range bs / 2 {
						cur.WriteByte('\\')
					}
					if bs%2 == 1 {
						cur.WriteByte('"')
						i++
					} else {
						inQuote = false
						i++
					}
				} else {
					for range bs {
						cur.WriteByte('\\')
					}
				}
			case '"':
				inQuote = false
			default:
				cur.WriteByte(c)
			}
			continue
		}

		switch c {
		case ' ', '\t':
			if hasToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				hasToken = false
			}
		case '"':
			inQuote = true
			hasToken = true
		case '|', '&', '>', '<', ';', '(', ')':
			// Shell redirection / chaining / grouping requires a shell.
			return "", nil, false
		default:
			cur.WriteByte(c)
			hasToken = true
		}
	}
	if inQuote {
		return "", nil, false
	}
	if hasToken {
		tokens = append(tokens, cur.String())
	}
	if len(tokens) == 0 || tokens[0] == "" {
		return "", nil, false
	}

	prog = tokens[0]
	// Reject env-var assignment prefix (e.g. "FOO=bar go test") or tilde expansion.
	if strings.ContainsRune(prog, '=') || strings.HasPrefix(prog, "~") {
		return "", nil, false
	}
	// Reject cmd.exe built-ins when invoked as bare command names.
	if !strings.ContainsAny(prog, `/\:`) {
		if cmdBuiltins[strings.ToLower(prog)] {
			return "", nil, false
		}
	}
	return prog, tokens[1:], true
}

// IsPythonExecutable reports whether programPath refers to a Python launcher.
func IsPythonExecutable(programPath string) bool {
	base := filepath.Base(strings.ReplaceAll(programPath, `\`, "/"))
	stem := strings.ToLower(strings.TrimSuffix(base, filepath.Ext(base)))
	switch stem {
	case "python", "python3", "pythonw", "py":
		return true
	}
	return false
}

// InjectPythonUTF8Env ensures PYTHONUTF8=1 and PYTHONIOENCODING=utf-8 are set
// in env unless already present (matched case-insensitively), preventing Python
// subprocesses on CJK Windows hosts from emitting local codepage text or raising
// UnicodeEncodeError on stdout/stderr pipes.
func InjectPythonUTF8Env(env []string) []string {
	hasUTF8 := false
	hasIO := false
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if strings.EqualFold(k, "PYTHONUTF8") {
			hasUTF8 = true
		} else if strings.EqualFold(k, "PYTHONIOENCODING") {
			hasIO = true
		}
	}
	if hasUTF8 && hasIO {
		return env
	}
	out := make([]string, len(env), len(env)+2)
	copy(out, env)
	if !hasUTF8 {
		out = append(out, "PYTHONUTF8=1")
	}
	if !hasIO {
		out = append(out, "PYTHONIOENCODING=utf-8")
	}
	return out
}

// appendWin32QuotedArg formats arg using standard Win32 CommandLineToArgvW
// quoting rules.
func appendWin32QuotedArg(out *strings.Builder, arg string) {
	needsQuotes := arg == "" || strings.ContainsAny(arg, " \t\"")
	if !needsQuotes {
		out.WriteString(arg)
		return
	}
	out.WriteByte('"')
	backslashes := 0
	for i := 0; i < len(arg); i++ {
		switch arg[i] {
		case '\\':
			backslashes++
		case '"':
			for range backslashes*2 + 1 {
				out.WriteByte('\\')
			}
			out.WriteByte('"')
			backslashes = 0
		default:
			for range backslashes {
				out.WriteByte('\\')
			}
			backslashes = 0
			out.WriteByte(arg[i])
		}
	}
	for range backslashes * 2 {
		out.WriteByte('\\')
	}
	out.WriteByte('"')
}

// BuildWin32CommandLine builds a Win32 UTF-16 NUL-terminated command line for
// direct CreateProcessW execution.
func BuildWin32CommandLine(program string, args []string) (string, error) {
	if strings.ContainsRune(program, 0) {
		return "", errors.New("program path contains embedded NUL")
	}
	var sb strings.Builder
	appendWin32QuotedArg(&sb, program)
	for _, a := range args {
		if strings.ContainsRune(a, 0) {
			return "", errors.New("process argument contains embedded NUL")
		}
		sb.WriteByte(' ')
		appendWin32QuotedArg(&sb, a)
	}
	cmdline := sb.String()
	if len(utf16.Encode([]rune(cmdline)))+1 > maxWin32CmdLineUTF16 {
		return "", fmt.Errorf("command line exceeds Win32 %d UTF-16 limit", maxWin32CmdLineUTF16)
	}
	return cmdline, nil
}

func appendCmdBatchArg(out *strings.Builder, arg string) error {
	if strings.ContainsAny(arg, "\"\r\n\x00") {
		return errors.New("batch script argument contains unsupported quote, newline, or NUL")
	}
	needsQuotes := arg == "" || strings.ContainsAny(arg, " \t;,=&|<>()^%!")
	if !needsQuotes {
		out.WriteString(arg)
		return nil
	}
	out.WriteByte('"')
	backslashes := 0
	for i := 0; i < len(arg); i++ {
		switch arg[i] {
		case '\\':
			backslashes++
		case '%':
			for range backslashes {
				out.WriteByte('\\')
			}
			backslashes = 0
			// Neutralize %VAR% expansion inside cmd.exe /d /s /c.
			out.WriteString("%%cd:~,%")
		default:
			for range backslashes {
				out.WriteByte('\\')
			}
			backslashes = 0
			out.WriteByte(arg[i])
		}
	}
	for range backslashes * 2 {
		out.WriteByte('\\')
	}
	out.WriteByte('"')
	return nil
}

// BuildCmdBatchCommandLine constructs a safe `cmd.exe /d /s /c "..."` command
// line for launching a .cmd or .bat shim with neutralized %VAR% expansion.
func BuildCmdBatchCommandLine(comspec, script string, args []string) (string, error) {
	if strings.ContainsAny(comspec, "\"\r\n\x00") {
		return "", errors.New("comspec path contains invalid characters")
	}
	if strings.ContainsAny(script, "\"\r\n\x00") {
		return "", errors.New("batch script path contains invalid characters")
	}
	var inner strings.Builder
	if err := appendCmdBatchArg(&inner, script); err != nil {
		return "", err
	}
	innerStr := inner.String()
	if !strings.HasPrefix(innerStr, `"`) {
		inner.Reset()
		inner.WriteByte('"')
		inner.WriteString(innerStr)
		inner.WriteByte('"')
	}
	for _, a := range args {
		inner.WriteByte(' ')
		if err := appendCmdBatchArg(&inner, a); err != nil {
			return "", err
		}
	}
	var cmdline strings.Builder
	appendWin32QuotedArg(&cmdline, comspec)
	cmdline.WriteString(` /d /s /c "`)
	cmdline.WriteString(inner.String())
	cmdline.WriteByte('"')
	out := cmdline.String()
	n := len(utf16.Encode([]rune(out)))
	if n > maxCmdExeChars {
		return "", fmt.Errorf("batch command line exceeds cmd.exe %d-char limit (%d chars)", maxCmdExeChars, n)
	}
	if n+1 > maxWin32CmdLineUTF16 {
		return "", fmt.Errorf("batch command line exceeds Win32 %d UTF-16 limit", maxWin32CmdLineUTF16)
	}
	return out, nil
}

// BuildCmdRawCommandLine constructs `cmd.exe /d /s /c "<command>"` with AutoRun
// disabled (/d) and deterministic outer-quote handling (/s).
func BuildCmdRawCommandLine(comspec, command string) (string, error) {
	if strings.ContainsAny(command, "\r\n\x00") {
		return "", errors.New("cmd command contains unsupported newline or NUL")
	}
	if strings.ContainsAny(comspec, "\"\r\n\x00") {
		return "", errors.New("comspec path contains invalid characters")
	}
	var cmdline strings.Builder
	appendWin32QuotedArg(&cmdline, comspec)
	cmdline.WriteString(` /d /s /c "`)
	cmdline.WriteString(command)
	cmdline.WriteByte('"')
	out := cmdline.String()
	n := len(utf16.Encode([]rune(out)))
	if n > maxCmdExeChars {
		return "", fmt.Errorf("cmd command exceeds cmd.exe %d-char limit (%d chars)", maxCmdExeChars, n)
	}
	if n+1 > maxWin32CmdLineUTF16 {
		return "", fmt.Errorf("cmd command exceeds Win32 %d UTF-16 limit", maxWin32CmdLineUTF16)
	}
	return out, nil
}

// BuildWindowsEnvBlock deduplicates env case-insensitively (last wins), sorts
// by uppercase key as required by CreateProcessW(CREATE_UNICODE_ENVIRONMENT),
// and encodes as a double-NUL-terminated UTF-16 block.
func BuildWindowsEnvBlock(env []string) []uint16 {
	type entry struct {
		upper string
		raw   string
	}
	byKey := make(map[string]string, len(env))
	for _, kv := range env {
		if strings.ContainsRune(kv, 0) {
			continue
		}
		// Preserve Windows drive-cwd entries like "=C:=C:\dir" while requiring
		// a valid non-empty key before '='.
		sep := strings.IndexByte(kv, '=')
		if sep == 0 {
			rest := kv[1:]
			if rel := strings.IndexByte(rest, '='); rel > 0 {
				sep = 1 + rel
			} else {
				continue
			}
		}
		if sep <= 0 {
			continue
		}
		key := kv[:sep]
		byKey[strings.ToUpper(key)] = kv
	}
	entries := make([]entry, 0, len(byKey))
	for upper, raw := range byKey {
		entries = append(entries, entry{upper: upper, raw: raw})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].upper < entries[j].upper
	})
	var block []uint16
	for _, e := range entries {
		block = append(block, utf16.Encode([]rune(e.raw))...)
		block = append(block, 0)
	}
	if len(block) == 0 {
		return []uint16{0, 0}
	}
	block = append(block, 0)
	return block
}
