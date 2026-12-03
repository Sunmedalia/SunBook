// Package sshcfg parses OpenSSH configuration files (~/.ssh/config and
// Include directives) and validates SSH target specifications safely.
package sshcfg

import (
	"bufio"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// HostEntry represents a concrete host alias discovered in ~/.ssh/config.
type HostEntry struct {
	Alias        string
	HostName     string
	User         string
	Port         int
	IdentityFile string
	ProxyJump    string
	SourceFile   string
	SourceLine   int
}

// Detail returns a compact summary for UI display.
func (h HostEntry) Detail() string {
	var parts []string
	addr := h.HostName
	if addr == "" {
		addr = h.Alias
	}
	if h.User != "" {
		addr = h.User + "@" + addr
	}
	if h.Port > 0 && h.Port != 22 {
		addr = fmt.Sprintf("%s:%d", addr, h.Port)
	}
	if addr != "" && addr != h.Alias {
		parts = append(parts, addr)
	}
	if h.ProxyJump != "" {
		parts = append(parts, "via "+h.ProxyJump)
	}
	return strings.Join(parts, " · ")
}

// Target represents a validated SSH destination and optional initial remote path.
type Target struct {
	Host string // ssh config alias or hostname/IP
	User string // optional user override
	Port int    // optional port override (0 = defer to ssh_config / 22)
	Path string // optional remote file or directory path
}

// Display returns a human-readable destination label without path.
func (t Target) Display() string {
	s := t.Host
	if t.User != "" {
		s = t.User + "@" + s
	}
	if t.Port > 0 && t.Port != 22 {
		s = fmt.Sprintf("%s:%d", s, t.Port)
	}
	return s
}

// Destination returns the OpenSSH user@host argument (without port).
func (t Target) Destination() string {
	if t.User != "" {
		return t.User + "@" + t.Host
	}
	return t.Host
}

// URI formats t as ssh://[user@]host[:port][/path].
func (t Target) URI() string {
	var b strings.Builder
	b.WriteString("ssh://")
	if t.User != "" {
		b.WriteString(t.User)
		b.WriteByte('@')
	}
	if strings.Contains(t.Host, ":") && !strings.HasPrefix(t.Host, "[") {
		b.WriteByte('[')
		b.WriteString(t.Host)
		b.WriteByte(']')
	} else {
		b.WriteString(t.Host)
	}
	if t.Port > 0 && t.Port != 22 {
		fmt.Fprintf(&b, ":%d", t.Port)
	}
	if t.Path != "" {
		if !strings.HasPrefix(t.Path, "/") {
			b.WriteByte('/')
		}
		b.WriteString(t.Path)
	}
	return b.String()
}

// Validate checks t against SSH option/argument injection and malformed values.
func (t Target) Validate() error {
	if strings.TrimSpace(t.Host) == "" {
		return errors.New("SSH host cannot be empty")
	}
	if strings.HasPrefix(t.Host, "-") {
		return fmt.Errorf("invalid SSH host %q: must not start with '-'", t.Host)
	}
	if hasUnsafeTokenChars(t.Host) {
		return fmt.Errorf("invalid SSH host %q: contains whitespace or control characters", t.Host)
	}
	if t.User != "" {
		if strings.HasPrefix(t.User, "-") || hasUnsafeTokenChars(t.User) {
			return fmt.Errorf("invalid SSH user %q", t.User)
		}
	}
	if t.Port < 0 || t.Port > 65535 {
		return fmt.Errorf("invalid SSH port %d", t.Port)
	}
	if strings.ContainsAny(t.Path, "\x00\r\n") {
		return errors.New("remote path contains invalid control characters")
	}
	return nil
}

func hasUnsafeTokenChars(s string) bool {
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// ParseTarget parses:
//   - ssh://[user@]host[:port][/path]
//   - [user@]host:/remote/path
//   - [user@]host[:port]
//   - ssh_config alias (e.g. "devbox")
func ParseTarget(raw string) (Target, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return Target{}, errors.New("empty SSH target")
	}
	if strings.HasPrefix(s, "ssh://") {
		u, err := url.Parse(s)
		if err != nil {
			return Target{}, fmt.Errorf("invalid ssh URI: %w", err)
		}
		t := Target{
			Host: u.Hostname(),
			Path: u.Path,
		}
		if u.User != nil {
			t.User = u.User.Username()
		}
		if ps := u.Port(); ps != "" {
			p, err := strconv.Atoi(ps)
			if err != nil {
				return Target{}, fmt.Errorf("invalid SSH port %q", ps)
			}
			t.Port = p
		}
		// Preserve "~/..." shorthand when user wrote ssh://host/~/proj.
		if strings.HasPrefix(t.Path, "/~/") || t.Path == "/~" {
			t.Path = strings.TrimPrefix(t.Path, "/")
		}
		if err := t.Validate(); err != nil {
			return Target{}, err
		}
		return t, nil
	}

	var t Target
	rest := s
	if at := strings.LastIndexByte(rest, '@'); at >= 0 {
		t.User = rest[:at]
		rest = rest[at+1:]
	}

	// Support bracketed IPv6: [::1]:2222 or [::1]:/path
	if strings.HasPrefix(rest, "[") {
		end := strings.IndexByte(rest, ']')
		if end < 0 {
			return Target{}, errors.New("unclosed '[' in SSH host")
		}
		t.Host = rest[1:end]
		tail := rest[end+1:]
		if strings.HasPrefix(tail, ":") {
			after := tail[1:]
			if strings.HasPrefix(after, "/") || strings.HasPrefix(after, "~") {
				t.Path = after
			} else if p, err := strconv.Atoi(after); err == nil {
				t.Port = p
			} else {
				t.Path = after
			}
		}
	} else if colon := strings.IndexByte(rest, ':'); colon >= 0 {
		t.Host = rest[:colon]
		after := rest[colon+1:]
		if after != "" {
			if p, err := strconv.Atoi(after); err == nil && p > 0 && p <= 65535 {
				t.Port = p
			} else {
				t.Path = after
			}
		}
	} else {
		t.Host = rest
	}

	if err := t.Validate(); err != nil {
		return Target{}, err
	}
	return t, nil
}

// DefaultConfigPath returns ~/.ssh/config.
func DefaultConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".ssh", "config")
}

// LoadHosts reads an OpenSSH config file (including Include directives) and
// returns concrete named Host entries in declaration order.
func LoadHosts(configPath string) ([]HostEntry, error) {
	if strings.TrimSpace(configPath) == "" {
		configPath = DefaultConfigPath()
	}
	if configPath == "" {
		return nil, nil
	}
	configPath = expandHome(configPath)
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		return nil, nil
	}
	visited := make(map[string]bool)
	var entries []HostEntry
	byAlias := make(map[string]int)
	if err := parseConfigFile(configPath, 0, visited, &entries, byAlias); err != nil {
		return nil, err
	}
	return entries, nil
}

func parseConfigFile(path string, depth int, visited map[string]bool, entries *[]HostEntry, byAlias map[string]int) error {
	if depth > 8 {
		return nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	if visited[abs] {
		return nil
	}
	visited[abs] = true

	f, err := os.Open(abs)
	if err != nil {
		if os.IsNotExist(err) || os.IsPermission(err) {
			return nil
		}
		return err
	}
	defer f.Close()

	baseDir := filepath.Dir(abs)
	sshDir := filepath.Dir(DefaultConfigPath())

	var activeIndices []int
	inMatchBlock := false

	scanner := bufio.NewScanner(f)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := stripSSHComment(scanner.Text())
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, val := splitSSHDirective(line)
		if key == "" {
			continue
		}
		switch strings.ToLower(key) {
		case "match":
			inMatchBlock = true
			activeIndices = nil
		case "host":
			inMatchBlock = false
			activeIndices = nil
			for _, pattern := range splitSSHArgs(val) {
				if !isConcreteHostAlias(pattern) {
					continue
				}
				if idx, exists := byAlias[pattern]; exists {
					activeIndices = append(activeIndices, idx)
					continue
				}
				idx := len(*entries)
				*entries = append(*entries, HostEntry{
					Alias:      pattern,
					SourceFile: abs,
					SourceLine: lineNo,
				})
				byAlias[pattern] = idx
				activeIndices = append(activeIndices, idx)
			}
		case "include":
			for _, pat := range splitSSHArgs(val) {
				pat = expandHome(pat)
				if !filepath.IsAbs(pat) {
					// OpenSSH resolves relative Include paths against ~/.ssh (or baseDir if custom).
					candidate := filepath.Join(baseDir, pat)
					matches, _ := filepath.Glob(candidate)
					if len(matches) == 0 && sshDir != "" && sshDir != baseDir {
						matches, _ = filepath.Glob(filepath.Join(sshDir, pat))
					}
					for _, m := range matches {
						_ = parseConfigFile(m, depth+1, visited, entries, byAlias)
					}
				} else {
					matches, _ := filepath.Glob(pat)
					for _, m := range matches {
						_ = parseConfigFile(m, depth+1, visited, entries, byAlias)
					}
				}
			}
		default:
			if inMatchBlock || len(activeIndices) == 0 {
				continue
			}
			v := strings.Trim(strings.TrimSpace(val), `"`)
			for _, idx := range activeIndices {
				h := &(*entries)[idx]
				switch strings.ToLower(key) {
				case "hostname":
					if h.HostName == "" {
						h.HostName = v
					}
				case "user":
					if h.User == "" {
						h.User = v
					}
				case "port":
					if h.Port == 0 {
						if p, err := strconv.Atoi(v); err == nil && p > 0 && p <= 65535 {
							h.Port = p
						}
					}
				case "identityfile":
					if h.IdentityFile == "" {
						h.IdentityFile = expandHome(v)
					}
				case "proxyjump":
					if h.ProxyJump == "" {
						h.ProxyJump = v
					}
				}
			}
		}
	}
	return scanner.Err()
}

func isConcreteHostAlias(p string) bool {
	if p == "" || strings.HasPrefix(p, "!") || strings.HasPrefix(p, "-") {
		return false
	}
	return !strings.ContainsAny(p, "*?")
}

func stripSSHComment(s string) string {
	inQuote := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			inQuote = !inQuote
		case '#':
			if !inQuote {
				return s[:i]
			}
		}
	}
	return s
}

func splitSSHDirective(line string) (key, val string) {
	for i := 0; i < len(line); i++ {
		if line[i] == ' ' || line[i] == '\t' || line[i] == '=' {
			key = line[:i]
			val = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line[i:]), "="))
			return key, val
		}
	}
	return line, ""
}

func splitSSHArgs(val string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	for i := 0; i < len(val); i++ {
		c := val[i]
		switch {
		case c == '"':
			inQuote = !inQuote
		case !inQuote && (c == ' ' || c == '\t'):
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteByte(c)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(p, "~"), "/"))
		}
	}
	return p
}
