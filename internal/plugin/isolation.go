package plugin

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
)

// IsolationDescription reports the active isolation boundary for manifest m.
func IsolationDescription(m Manifest) string {
	if m.IsDeclarative() {
		return "Host-managed LSP (no plugin worker; external language server runs with user permissions in trusted workspaces)"
	}
	desc := platformIsolationDescription(m)
	if m.Allows(LSPServer) {
		desc += "; external LSP runs unsandboxed in trusted workspaces"
	}
	return desc
}

// Do not pass editor credentials, loader injection variables, shell startup
// hooks or language package paths to extensions. Plugins get an explicit,
// reproducible environment and a disposable home instead.
func pluginEnvironment(scratch, executable string) []string {
	if goruntime.GOOS == "windows" {
		return windowsPluginEnvironment(scratch, executable)
	}
	env := []string{
		"SUNBOOK_PLUGIN_API=1",
		"HOME=" + scratch,
		"TMPDIR=" + scratch + string(filepath.Separator),
		"TMP=" + scratch,
		"TEMP=" + scratch,
		"XDG_CACHE_HOME=" + scratch,
		"XDG_CONFIG_HOME=" + scratch,
		"XDG_DATA_HOME=" + scratch,
		"PATH=" + filepath.Dir(executable) + ":/usr/bin:/bin:/usr/sbin:/sbin:/opt/homebrew/bin:/usr/local/bin",
		"PYTHONNOUSERSITE=1",
		"PYTHONDONTWRITEBYTECODE=1",
		"PYTHONUTF8=1",
		"PYTHONIOENCODING=utf-8",
		"TERM=dumb",
	}
	for _, key := range []string{"LANG", "LC_ALL", "LC_CTYPE", "TZ"} {
		if value, ok := os.LookupEnv(key); ok && !strings.ContainsRune(value, 0) {
			env = append(env, key+"="+value)
		}
	}
	return env
}

func windowsPluginEnvironment(scratch, executable string) []string {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = os.Getenv("WINDIR")
	}
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	exeDir := filepath.Dir(executable)
	pathParts := []string{exeDir}
	if strings.HasPrefix(strings.ToLower(filepath.Base(executable)), "python") {
		// Conda Windows Python keeps OpenSSL/runtime DLLs in Library\bin next to python.exe.
		for _, extraDir := range []string{
			filepath.Join(exeDir, "Library", "bin"),
			filepath.Join(exeDir, "DLLs"),
		} {
			if st, err := os.Stat(extraDir); err == nil && st.IsDir() {
				pathParts = append(pathParts, extraDir)
			}
		}
	}
	pathParts = append(pathParts,
		filepath.Join(sysRoot, "System32"),
		sysRoot,
	)
	env := []string{
		"SUNBOOK_PLUGIN_API=1",
		"HOME=" + scratch,
		"USERPROFILE=" + scratch,
		"APPDATA=" + scratch,
		"LOCALAPPDATA=" + scratch,
		"TMP=" + scratch,
		"TEMP=" + scratch,
		"XDG_CACHE_HOME=" + scratch,
		"XDG_CONFIG_HOME=" + scratch,
		"XDG_DATA_HOME=" + scratch,
		"PATH=" + strings.Join(pathParts, string(os.PathListSeparator)),
		"PYTHONNOUSERSITE=1",
		"PYTHONDONTWRITEBYTECODE=1",
		"PYTHONUTF8=1",
		"PYTHONIOENCODING=utf-8",
		"TERM=dumb",
	}
	for _, key := range []string{
		"SystemRoot", "WINDIR", "COMSPEC", "PATHEXT", "SystemDrive",
		"NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE",
		"LANG", "LC_ALL", "LC_CTYPE", "TZ",
	} {
		if value, ok := os.LookupEnv(key); ok && !strings.ContainsRune(value, 0) {
			env = append(env, key+"="+value)
		}
	}
	return env
}
