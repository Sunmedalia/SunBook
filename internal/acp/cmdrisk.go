package acp

import (
	"strings"
)

// CommandRisk classifies shell command blast radius for deterministic approval policy.
type CommandRisk uint8

const (
	RiskLow    CommandRisk = iota // clearly read-only inspection commands
	RiskMedium                    // workspace builds, tests, formatters, normal dev commands
	RiskHigh                      // destructive, privilege-escalating, piped network exec, or git history rewrite
)

func (r CommandRisk) String() string {
	switch r {
	case RiskLow:
		return "low"
	case RiskHigh:
		return "high"
	default:
		return "medium"
	}
}

// ClassifyCommandRisk inspects a shell command string conservatively.
// Any shell chaining, redirection, or subshell defaults to at least Medium;
// destructive/network-pipe/privilege patterns always escalate to High.
//
// It is a best-effort deny-list used to pick the approval UX (e.g. High never
// offers or honors allow_always); it is NOT a sandbox.
func ClassifyCommandRisk(command string) (CommandRisk, string) {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return RiskHigh, "empty command"
	}
	lower := strings.ToLower(trimmed)
	// Collapse whitespace so "rm  -rf" / tabs cannot dodge substring checks.
	collapsed := strings.Join(strings.Fields(lower), " ")

	highPatterns := []struct {
		needle string
		reason string
	}{
		{"sudo ", "privilege escalation"},
		{"doas ", "privilege escalation"},
		{"mkfs", "filesystem format"},
		{"dd if=", "raw disk write"},
		{"dd of=", "raw disk write"},
		{"git reset --hard", "hard git reset"},
		{"git clean -f", "force clean untracked files"},
		{"git clean -d", "force clean untracked files"},
		{"git checkout -- .", "discard working tree changes"},
		{"git restore .", "discard working tree changes"},
		{"git branch -d", "branch deletion"},
		{"git filter-branch", "history rewrite"},
		{"chmod -r 777", "broad permission change"},
		{"chown -r", "recursive ownership change"},
		{":(){", "fork bomb"},
		{"shred ", "secure file deletion"},
		{"truncate -s", "file truncation"},
	}
	for _, hp := range highPatterns {
		if strings.Contains(collapsed, hp.needle) {
			return RiskHigh, hp.reason
		}
	}
	if hasFindExec(collapsed) {
		return RiskHigh, "find with exec/delete"
	}
	if hasRecursiveForceRemove(collapsed) {
		return RiskHigh, "recursive force delete"
	}
	if hasWindowsRecursiveDelete(collapsed) {
		return RiskHigh, "windows recursive delete"
	}
	if reason := windowsHighRiskReason(collapsed); reason != "" {
		return RiskHigh, reason
	}
	if hasForcePush(collapsed) {
		return RiskHigh, "force push"
	}
	if hasRemoteScriptFetch(collapsed) && pipesIntoShell(collapsed) {
		return RiskHigh, "piped remote script execution"
	}
	if hasRedirectOutsideWorkspace(collapsed) {
		return RiskHigh, "redirection outside workspace"
	}

	// Allow simple read-only pipelines (a | b | c) where NO other shell
	// metacharacters (;, &, >, <, `, $, (), {}, \n, ||) appear and every stage is RiskLow.
	if strings.Contains(trimmed, "|") && !strings.Contains(trimmed, "||") && !strings.ContainsAny(trimmed, ";&><`$(){}\n") {
		parts := strings.Split(trimmed, "|")
		allLow := len(parts) >= 2
		for _, part := range parts {
			seg := strings.TrimSpace(part)
			if seg == "" {
				allLow = false
				break
			}
			r, _ := ClassifyCommandRisk(seg)
			if r != RiskLow {
				allLow = false
				break
			}
		}
		if allLow {
			return RiskLow, "read-only pipeline"
		}
		return RiskMedium, "compound shell expression"
	}

	// Shell metacharacters prevent guaranteeing pure read-only execution.
	if strings.ContainsAny(trimmed, ";|&><`$(){}\n") {
		return RiskMedium, "compound shell expression"
	}

	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return RiskMedium, ""
	}
	bin := normalizeRiskBinName(fields[0])
	switch bin {
	case "ls", "dir", "pwd", "cat", "type", "head", "tail", "wc", "stat", "which", "where", "file", "echo", "printf", "uname", "ver",
		"nl", "cut", "tr", "uniq", "basename", "dirname", "realpath", "du", "df", "date", "whoami", "hostname", "jq", "diff", "findstr":
		return RiskLow, "read-only command"
	case "sort":
		for _, f := range fields[1:] {
			lf := strings.ToLower(f)
			if lf == "-o" || strings.HasPrefix(lf, "-o") || strings.HasPrefix(lf, "--output") {
				return RiskMedium, "sort writes output file"
			}
		}
		return RiskLow, "read-only sort"
	case "rg", "grep", "tree":
		if bin == "rg" && (strings.Contains(lower, "--pre") || strings.Contains(lower, "--search-zip") || strings.Contains(lower, " -z")) {
			return RiskMedium, "ripgrep preprocessor executes commands"
		}
		if bin == "tree" && strings.Contains(lower, " -o") {
			return RiskMedium, "tree writes output file"
		}
		return RiskLow, "read-only search"
	case "find":
		for _, f := range fields[1:] {
			switch strings.ToLower(f) {
			case "-exec", "-execdir", "-ok", "-okdir", "-delete":
				return RiskHigh, "find with exec/delete"
			case "-fprint", "-fprint0", "-fprintf", "-fls":
				return RiskMedium, "find writes output file"
			}
		}
		return RiskLow, "read-only search"
	case "git":
		if len(fields) >= 2 {
			sub := strings.ToLower(fields[1])
			switch sub {
			case "status", "diff", "log", "show", "rev-parse", "blame", "ls-files", "ls-tree", "describe", "shortlog", "rev-list", "cat-file", "grep", "--version":
				if strings.Contains(lower, "--output") || strings.Contains(lower, "--ext-diff") {
					return RiskMedium, "git writes output or runs external diff"
				}
				return RiskLow, "read-only git query"
			case "branch":
				// Read-only only when listing/showing branches (no positional branch creation or delete/move/copy flags).
				readOnly := true
				for _, f := range fields[2:] {
					if !strings.HasPrefix(f, "-") {
						readOnly = false
						break
					}
					switch f {
					case "-a", "--all", "-r", "--remotes", "-v", "-vv", "--verbose", "--list", "--show-current", "--merged", "--no-merged", "--contains":
					default:
						readOnly = false
					}
				}
				if readOnly {
					return RiskLow, "read-only git branch query"
				}
			case "tag":
				if len(fields) == 2 || (len(fields) == 3 && (fields[2] == "-l" || fields[2] == "--list")) {
					return RiskLow, "read-only git tag list"
				}
			case "remote":
				if len(fields) == 2 || (len(fields) == 3 && (fields[2] == "-v" || fields[2] == "--verbose")) {
					return RiskLow, "read-only git remote list"
				}
			case "config":
				if len(fields) >= 3 && (fields[2] == "--get" || fields[2] == "--get-all" || fields[2] == "--list" || fields[2] == "-l") {
					return RiskLow, "read-only git config query"
				}
			}
		}
		return RiskMedium, "git mutation"
	case "go":
		if len(fields) >= 2 {
			switch fields[1] {
			case "version":
				return RiskLow, "read-only go inspection"
			case "env":
				for _, f := range fields[2:] {
					if f == "-w" || f == "-u" || strings.HasPrefix(f, "-w=") || strings.HasPrefix(f, "-u=") {
						return RiskMedium, "go env mutation"
					}
				}
				return RiskLow, "read-only go inspection"
			case "list", "doc":
				return RiskLow, "read-only go inspection"
			}
		}
		return RiskMedium, "go toolchain command"
	case "node", "npm", "npx", "python", "python3", "rustc", "cargo", "gh":
		if len(fields) == 2 && (fields[1] == "--version" || fields[1] == "-v" || fields[1] == "-V") {
			return RiskLow, "read-only version check"
		}
	}
	return RiskMedium, "workspace command"
}

// hasRecursiveForceRemove detects rm with both recursive and force flags in any
// spelling: -rf, -fr, -Rf, -r -f, --recursive --force, etc.
func hasRecursiveForceRemove(collapsed string) bool {
	for _, seg := range splitShellSegments(collapsed) {
		fields := strings.Fields(seg)
		for i, f := range fields {
			base := normalizeRiskBinName(f)
			if base != "rm" {
				continue
			}
			recursive, force := false, false
			for _, arg := range fields[i+1:] {
				switch {
				case arg == "--recursive":
					recursive = true
				case arg == "--force":
					force = true
				case strings.HasPrefix(arg, "--"):
				case strings.HasPrefix(arg, "-"):
					if strings.ContainsAny(arg, "r") {
						recursive = true
					}
					if strings.Contains(arg, "f") {
						force = true
					}
				}
			}
			if recursive && force {
				return true
			}
			// rm -r alone on broad targets is still dangerous.
			if recursive {
				for _, arg := range fields[i+1:] {
					if arg == "/" || arg == "~" || arg == "*" || arg == "." || arg == ".." || strings.HasPrefix(arg, "/") || strings.HasPrefix(arg, "~") {
						return true
					}
				}
			}
		}
	}
	return false
}

func hasForcePush(collapsed string) bool {
	for _, seg := range splitShellSegments(collapsed) {
		fields := strings.Fields(seg)
		for i := 0; i+1 < len(fields); i++ {
			if normalizeRiskBinName(fields[i]) != "git" {
				continue
			}
			// Skip global options like -c k=v / -C dir.
			j := i + 1
			for j < len(fields) && strings.HasPrefix(fields[j], "-") {
				if fields[j] == "-c" || fields[j] == "-C" {
					j++
				}
				j++
			}
			if j >= len(fields) || fields[j] != "push" {
				continue
			}
			for _, arg := range fields[j+1:] {
				if arg == "-f" || strings.HasPrefix(arg, "--force") || arg == "--mirror" || arg == "--delete" || arg == "-d" ||
					(strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg, "f")) ||
					strings.HasPrefix(arg, "+") || strings.HasPrefix(arg, ":") {
					return true
				}
			}
		}
	}
	return false
}

func pipesIntoShell(collapsed string) bool {
	segs := strings.Split(collapsed, "|")
	for _, seg := range segs[1:] {
		fields := strings.Fields(seg)
		if len(fields) == 0 {
			continue
		}
		bin := normalizeRiskBinName(fields[0])
		if bin == "sudo" && len(fields) > 1 {
			bin = normalizeRiskBinName(fields[1])
		}
		switch bin {
		case "sh", "bash", "zsh", "dash", "ksh", "fish", "python", "python3", "perl", "ruby", "node",
			"iex", "invoke-expression", "powershell", "pwsh", "cmd":
			return true
		}
	}
	return false
}

func splitShellSegments(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return r == ';' || r == '&' || r == '|' || r == '\n' || r == '(' || r == ')' || r == '`'
	})
}

func hasFindExec(collapsed string) bool {
	for _, seg := range splitShellSegments(collapsed) {
		fields := strings.Fields(seg)
		for i, f := range fields {
			base := normalizeRiskBinName(f)
			if base != "find" {
				continue
			}
			for _, arg := range fields[i+1:] {
				switch arg {
				case "-exec", "-execdir", "-ok", "-okdir", "-delete":
					return true
				}
			}
		}
	}
	return false
}

func normalizeRiskBinName(tok string) string {
	b := strings.ToLower(strings.Trim(tok, `"'`))
	if idx := strings.LastIndexAny(b, `/\`); idx >= 0 {
		b = b[idx+1:]
	}
	return strings.TrimSuffix(b, ".exe")
}

func hasRemoteScriptFetch(collapsed string) bool {
	for _, seg := range splitShellSegments(collapsed) {
		fields := strings.Fields(seg)
		if len(fields) == 0 {
			continue
		}
		switch normalizeRiskBinName(fields[0]) {
		case "curl", "wget", "iwr", "irm", "invoke-webrequest", "invoke-restmethod":
			return true
		}
	}
	return false
}

func hasWindowsSlashFlag(arg string, flag byte) bool {
	if len(arg) < 2 || arg[0] != '/' {
		return false
	}
	for _, seg := range strings.Split(arg[1:], "/") {
		if len(seg) == 1 && seg[0] == flag {
			return true
		}
	}
	return false
}

func hasWindowsRecursiveDelete(collapsed string) bool {
	for _, seg := range splitShellSegments(collapsed) {
		fields := strings.Fields(seg)
		if len(fields) == 0 {
			continue
		}
		bin := normalizeRiskBinName(fields[0])
		switch bin {
		case "rmdir", "rd", "del", "erase":
			for _, arg := range fields[1:] {
				if hasWindowsSlashFlag(arg, 's') {
					return true
				}
			}
		case "remove-item", "ri":
			recursive, force, broad := false, false, false
			for _, arg := range fields[1:] {
				switch {
				case arg == "-recurse" || arg == "-r":
					recursive = true
				case arg == "-force" || arg == "-f":
					force = true
				case arg == "/" || arg == `\` || arg == "~" || arg == "*" || arg == "." || arg == ".." ||
					strings.HasPrefix(arg, "/") || strings.HasPrefix(arg, `\`) || strings.HasPrefix(arg, "~") ||
					(len(arg) >= 3 && arg[1] == ':' && (arg[2] == '\\' || arg[2] == '/')):
					broad = true
				}
			}
			if recursive && (force || broad) {
				return true
			}
		}
	}
	return false
}

func windowsHighRiskReason(collapsed string) string {
	for _, seg := range splitShellSegments(collapsed) {
		fields := strings.Fields(seg)
		if len(fields) == 0 {
			continue
		}
		bin := normalizeRiskBinName(fields[0])
		switch bin {
		case "format":
			return "filesystem format"
		case "diskpart", "bcdedit":
			return "disk or boot configuration mutation"
		case "takeown", "icacls":
			return "windows acl/ownership mutation"
		case "runas":
			return "privilege escalation"
		case "reg":
			if len(fields) >= 2 && fields[1] == "delete" {
				return "windows registry deletion"
			}
		case "start-process":
			for i := 1; i+1 < len(fields); i++ {
				if fields[i] == "-verb" && fields[i+1] == "runas" {
					return "privilege escalation"
				}
			}
		case "powershell", "pwsh":
			for _, arg := range fields[1:] {
				if arg == "-enc" || arg == "-encodedcommand" || arg == "-e" || arg == "-ec" {
					return "encoded powershell execution"
				}
			}
		}
	}
	return ""
}

func hasRedirectOutsideWorkspace(collapsed string) bool {
	if strings.Contains(collapsed, "> /") || strings.Contains(collapsed, ">/") ||
		strings.Contains(collapsed, "> ~") || strings.Contains(collapsed, ">~") ||
		strings.Contains(collapsed, `> \`) || strings.Contains(collapsed, `>\`) {
		return true
	}
	for i := 0; i < len(collapsed); i++ {
		if collapsed[i] != '>' {
			continue
		}
		j := i + 1
		for j < len(collapsed) && (collapsed[j] == '>' || collapsed[j] == ' ' || collapsed[j] == '\t') {
			j++
		}
		if j+2 < len(collapsed) && collapsed[j] >= 'a' && collapsed[j] <= 'z' && collapsed[j+1] == ':' &&
			(collapsed[j+2] == '\\' || collapsed[j+2] == '/') {
			return true
		}
	}
	return false
}
