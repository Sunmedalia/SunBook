package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// Keep Unix domain socket paths safely below macOS's 104-byte sun_path limit.
	maxRuntimeDirLen = 78
	pingTimeout      = 400 * time.Millisecond
	shutdownTimeout  = 3 * time.Second
)

type Metadata struct {
	ProtocolVersion    int       `json:"protocolVersion"`
	ID                 string    `json:"id"`
	PID                int       `json:"pid"`
	Root               string    `json:"root"`
	ConfigPath         string    `json:"configPath"`
	SocketPath         string    `json:"socketPath"`
	Version            string    `json:"version,omitempty"`
	StartedAt          time.Time `json:"startedAt"`
	Attached           bool      `json:"attached"`
	LastAttachedAt     time.Time `json:"lastAttachedAt,omitempty"`
	OpenDocs           int       `json:"openDocs,omitempty"`
	DirtyDocs          int       `json:"dirtyDocs,omitempty"`
	Terminals          int       `json:"terminals,omitempty"`
	ForwardedPorts     int       `json:"forwardedPorts,omitempty"`
	ActiveAgents       int       `json:"activeAgents,omitempty"`
	PendingPermissions int       `json:"pendingPermissions,omitempty"`
	PendingReviews     int       `json:"pendingReviews,omitempty"`
	WorkspaceMode      string    `json:"workspaceMode,omitempty"` // "ide" or "ade"
	ActiveLanes        int       `json:"activeLanes,omitempty"`
	RunningLanes       int       `json:"runningLanes,omitempty"`
}

type Info struct {
	ID                 string
	PID                int
	Root               string
	ConfigPath         string
	SocketPath         string
	MetaPath           string
	Attached           bool
	OpenDocs           int
	DirtyDocs          int
	Terminals          int
	ForwardedPorts     int
	ActiveAgents       int
	PendingPermissions int
	PendingReviews     int
	WorkspaceMode      string
	ActiveLanes        int
	RunningLanes       int
	StartedAt          time.Time
	LastAttachedAt     time.Time
	Version            string
	ProtocolVersion    int
	SafeShutdown       bool
	IdleShutdown       bool
}

// CanonicalPath returns an absolute, clean path with symlinks resolved on the
// longest existing prefix so /tmp and /private/tmp (or non-existent files inside
// symlinked dirs) always compare equal. Filesystem whitespace is preserved verbatim.
func CanonicalPath(path string) string {
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	path = filepath.Clean(path)
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(real)
	}
	// Resolve symlinks on the longest existing ancestor when leaf doesn't exist yet.
	cur := path
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return path
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				real = filepath.Join(real, tail[i])
			}
			return filepath.Clean(real)
		}
	}
}

// ResolveTarget resolves an optional CLI path argument into the canonical
// project directory and optional file path, matching ui.New semantics.
// Only an empty string is treated as omitted; whitespace in filenames is preserved.
func ResolveTarget(arg string) (targetDir, targetFile string, err error) {
	if arg == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", "", err
		}
		return CanonicalPath(cwd), "", nil
	}
	abs, err := filepath.Abs(arg)
	if err != nil {
		return "", "", err
	}
	st, statErr := os.Stat(abs)
	if statErr == nil && st.IsDir() {
		return CanonicalPath(abs), "", nil
	}
	if statErr == nil || os.IsNotExist(statErr) {
		dir := CanonicalPath(filepath.Dir(abs))
		file := CanonicalPath(abs)
		return dir, file, nil
	}
	return "", "", statErr
}

// IsPathWithin reports whether target equals base or lies strictly inside base.
func IsPathWithin(base, target string) bool {
	base = CanonicalPath(base)
	target = CanonicalPath(target)
	if base == "" || target == "" {
		return false
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// GenerateID returns a random 8-hex-character identifier for a daemon instance.
func GenerateID() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func configNamespaceKey(configPath string) string {
	canon := CanonicalPath(configPath)
	if canon == "" {
		canon = "default"
	}
	sum := sha256.Sum256([]byte(canon))
	return hex.EncodeToString(sum[:4])
}

// RuntimeDir returns a short, user-private directory for daemon sockets and
// metadata scoped to configPath.
func RuntimeDir(configPath string) (string, error) {
	if !Supported() {
		return "", ErrUnsupported
	}
	if custom := os.Getenv("SUNBOOK_DAEMON_DIR"); custom != "" {
		dir := CanonicalPath(custom)
		if err := ensurePrivateDir(dir); err != nil {
			return "", err
		}
		return dir, nil
	}
	key := configNamespaceKey(configPath)
	uid := os.Getuid()
	var candidates []string
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		candidates = append(candidates, filepath.Join(xdg, "sb-"+key))
	}
	if tmp := os.TempDir(); tmp != "" {
		candidates = append(candidates, filepath.Join(tmp, fmt.Sprintf("sb-%d-%s", uid, key)))
	}
	candidates = append(candidates, filepath.Join("/tmp", fmt.Sprintf("sb-%d-%s", uid, key)))
	var lastErr error
	for _, dir := range candidates {
		if len(dir) > maxRuntimeDirLen {
			continue
		}
		if err := ensurePrivateDir(dir); err != nil {
			lastErr = err
			continue
		}
		return dir, nil
	}
	if lastErr != nil {
		return "", lastErr
	}
	return "", fmt.Errorf("could not select a short daemon runtime directory")
}

// WriteMetadata atomically writes daemon metadata with 0600 permissions.
func WriteMetadata(metaPath string, meta Metadata) error {
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := filepath.Dir(metaPath)
	tmp, err := os.CreateTemp(dir, ".meta-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, metaPath); err != nil {
		return err
	}
	ok = true
	return nil
}

func ReadMetadata(metaPath string) (Metadata, error) {
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return Metadata{}, err
	}
	var meta Metadata
	if err := json.Unmarshal(raw, &meta); err != nil {
		return Metadata{}, err
	}
	return meta, nil
}

func RemoveFiles(sockPath, metaPath string) {
	if sockPath != "" {
		_ = os.Remove(sockPath)
	}
	if metaPath != "" {
		_ = os.Remove(metaPath)
	}
}

// Ping probes a daemon socket and returns its live status.
func Ping(sockPath string, timeout time.Duration) (WelcomeResponse, error) {
	if timeout <= 0 {
		timeout = pingTimeout
	}
	conn, err := net.DialTimeout("unix", sockPath, timeout)
	if err != nil {
		return WelcomeResponse{}, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	req := HelloRequest{
		ProtocolVersion: ProtocolVersion,
		Mode:            ModePing,
	}
	if err := WriteJSONFrame(conn, FrameHello, req); err != nil {
		return WelcomeResponse{}, err
	}
	typ, payload, err := ReadFrame(conn)
	if err != nil {
		return WelcomeResponse{}, err
	}
	if typ != FrameWelcome {
		return WelcomeResponse{}, fmt.Errorf("unexpected response frame %d", typ)
	}
	var resp WelcomeResponse
	if err := DecodeJSONFrame(payload, &resp); err != nil {
		return WelcomeResponse{}, err
	}
	if !resp.OK {
		if resp.Error != "" {
			return resp, errors.New(resp.Error)
		}
		return resp, errors.New("daemon ping rejected")
	}
	return resp, nil
}

// RequestReloadConfig notifies a running daemon that shared configuration on
// disk has changed and should be synchronized into its live UI state.
func RequestReloadConfig(ctx context.Context, sockPath string, timeout time.Duration) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = pingTimeout
	}
	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline := time.Now().Add(timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopCancel()

	req := HelloRequest{
		ProtocolVersion: ProtocolVersion,
		Mode:            ModeReloadConfig,
	}
	if err := WriteJSONFrame(conn, FrameHello, req); err != nil {
		return err
	}
	typ, payload, err := ReadFrame(conn)
	if err != nil {
		return err
	}
	if typ != FrameWelcome {
		return fmt.Errorf("unexpected reload response frame %d", typ)
	}
	var resp WelcomeResponse
	if err := DecodeJSONFrame(payload, &resp); err != nil {
		return err
	}
	if !resp.OK {
		if resp.Error != "" {
			return errors.New(resp.Error)
		}
		return errors.New("daemon rejected config reload")
	}
	return nil
}

// NotifyConfigChanged best-effort notifies all sibling running daemons sharing
// configPath (excluding excludeID) so global settings such as mouseCapture
// apply immediately across every SunBook workspace.
func NotifyConfigChanged(ctx context.Context, configPath, excludeID string) {
	if !Supported() || configPath == "" {
		return
	}
	dir, err := RuntimeDir(configPath)
	if err != nil {
		return
	}
	NotifyConfigChangedInDir(ctx, dir, configPath, excludeID)
}

// NotifyConfigChangedInDir broadcasts ModeReloadConfig to sibling daemons
// registered inside dir whose configPath matches.
func NotifyConfigChangedInDir(ctx context.Context, dir, configPath, excludeID string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	wantCfg := CanonicalPath(configPath)
	var sockets []string
	seen := map[string]bool{}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		meta, err := ReadMetadata(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		if excludeID != "" && meta.ID == excludeID {
			continue
		}
		if wantCfg != "" && meta.ConfigPath != "" && CanonicalPath(meta.ConfigPath) != wantCfg {
			continue
		}
		sockPath := meta.SocketPath
		if sockPath == "" {
			sockPath = filepath.Join(dir, strings.TrimSuffix(name, ".json")+".sock")
		}
		if seen[sockPath] {
			continue
		}
		seen[sockPath] = true
		sockets = append(sockets, sockPath)
	}
	if len(sockets) == 0 {
		return
	}
	var wg sync.WaitGroup
	for _, sockPath := range sockets {
		wg.Add(1)
		go func(sock string) {
			defer wg.Done()
			_ = RequestReloadConfig(ctx, sock, pingTimeout)
		}(sockPath)
	}
	wg.Wait()
}

// RequestShutdown asks a live daemon to save its session and exit cleanly.
// When force is false, it first verifies via Ping that the daemon advertises
// SafeShutdown so older daemons lacking unsaved-change checks cannot lose drafts.
func RequestShutdown(sockPath string, force bool, timeout time.Duration) error {
	return requestShutdownWithOptions(sockPath, force, false, timeout)
}

// RequestIdleShutdown asks a live daemon to exit only if it is completely idle
// (detached, no running terminals, and no unsaved buffers).
func RequestIdleShutdown(sockPath string, timeout time.Duration) error {
	return requestShutdownWithOptions(sockPath, false, true, timeout)
}

func requestShutdownWithOptions(sockPath string, force, idleOnly bool, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = shutdownTimeout
	}
	deadline := time.Now().Add(timeout)
	if !force {
		pingResp, err := Ping(sockPath, time.Until(deadline))
		if err != nil {
			return err
		}
		if !pingResp.SafeShutdown {
			if pingResp.DirtyDocs > 0 {
				return &UnsavedChangesError{
					Root:      pingResp.Root,
					DirtyDocs: pingResp.DirtyDocs,
					Message:   fmt.Sprintf("cannot safely stop older daemon for %s (%d unsaved file(s)): daemon does not support unsaved-change checks; reattach to save or retry with --force", pingResp.Root, pingResp.DirtyDocs),
				}
			}
			return &ShutdownRefusedError{
				Message: fmt.Sprintf("cannot safely stop older daemon for %s: daemon does not support unsaved-change checks; reattach to save or retry with --force", pingResp.Root),
			}
		}
		if idleOnly {
			if !pingResp.IdleShutdown {
				return &ShutdownRefusedError{
					Message: fmt.Sprintf("cannot safely idle-stop older daemon for %s: daemon does not support atomic idle-shutdown checks; stop manually with 'sunbook --kill-daemon'", pingResp.Root),
				}
			}
			if pingResp.DirtyDocs > 0 {
				return &UnsavedChangesError{
					Root:      pingResp.Root,
					DirtyDocs: pingResp.DirtyDocs,
				}
			}
			if pingResp.Attached {
				return &ShutdownRefusedError{
					Message: fmt.Sprintf("cannot stop active daemon for %s: client terminal is currently attached", pingResp.Root),
				}
			}
			if pingResp.Terminals > 0 {
				return &ShutdownRefusedError{
					Message: fmt.Sprintf("cannot stop active daemon for %s: %d running terminal(s)", pingResp.Root, pingResp.Terminals),
				}
			}
			if pingResp.ForwardedPorts > 0 {
				return &ShutdownRefusedError{
					Message: fmt.Sprintf("cannot stop active daemon for %s: %d forwarded port(s)", pingResp.Root, pingResp.ForwardedPorts),
				}
			}
			if pingResp.ActiveAgents > 0 || pingResp.PendingPermissions > 0 || pingResp.RunningLanes > 0 {
				return &ShutdownRefusedError{
					Message: activeWorkRefusalMessage(pingResp.Root, pingResp.ActiveAgents, pingResp.PendingPermissions, pingResp.RunningLanes),
				}
			}
		}
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return &ShutdownTimeoutError{}
	}
	conn, err := net.DialTimeout("unix", sockPath, remaining)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(deadline)
	// Leave headroom so the server's structured timeout/status frame always
	// arrives before this socket's read deadline expires.
	serverBudget := time.Until(deadline) - 300*time.Millisecond
	if serverBudget <= 0 {
		serverBudget = time.Until(deadline) / 2
	}
	if serverBudget < 20*time.Millisecond {
		serverBudget = 20 * time.Millisecond
	}
	req := HelloRequest{
		ProtocolVersion: ProtocolVersion,
		Mode:            ModeShutdown,
		Force:           force,
		IdleOnly:        idleOnly,
		TimeoutMs:       int(serverBudget / time.Millisecond),
	}
	if err := WriteJSONFrame(conn, FrameHello, req); err != nil {
		return err
	}
	typ, payload, err := ReadFrame(conn)
	if err != nil {
		return err
	}
	if typ != FrameWelcome {
		return fmt.Errorf("unexpected shutdown response frame %d", typ)
	}
	var resp WelcomeResponse
	if err := DecodeJSONFrame(payload, &resp); err != nil {
		return err
	}
	if !resp.OK {
		switch resp.Code {
		case CodeUnsavedChanges:
			return &UnsavedChangesError{
				Root:      resp.Root,
				DirtyDocs: resp.DirtyDocs,
				Message:   resp.Error,
			}
		case CodeShutdownInProgress:
			return &ShutdownInProgressError{Message: resp.Error}
		case CodeShutdownTimeout:
			return &ShutdownTimeoutError{Message: resp.Error}
		default:
			return &ShutdownRefusedError{Message: resp.Error}
		}
	}
	return nil
}

// List returns all live daemons registered under configPath's namespace and
// cleans up stale socket/metadata pairs from dead processes.
func List(configPath string) ([]Info, error) {
	dir, err := RuntimeDir(configPath)
	if err != nil {
		return nil, err
	}
	return ListInDir(dir)
}

// ListInDir enumerates live daemons inside an explicit runtime directory.
func ListInDir(dir string) ([]Info, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	knownSocks := map[string]bool{}
	var live []Info
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		metaPath := filepath.Join(dir, name)
		meta, err := ReadMetadata(metaPath)
		if err != nil {
			if info, statErr := entry.Info(); statErr == nil && time.Since(info.ModTime()) > 5*time.Second {
				_ = os.Remove(metaPath)
			}
			continue
		}
		sockPath := meta.SocketPath
		if sockPath == "" {
			sockPath = filepath.Join(dir, strings.TrimSuffix(name, ".json")+".sock")
		}
		knownSocks[filepath.Base(sockPath)] = true
		resp, pingErr := Ping(sockPath, pingTimeout)
		if pingErr != nil {
			if !processAlive(meta.PID) {
				RemoveFiles(sockPath, metaPath)
			}
			continue
		}
		root := resp.Root
		if root == "" {
			root = meta.Root
		}
		pid := resp.PID
		if pid == 0 {
			pid = meta.PID
		}
		id := resp.ID
		if id == "" {
			id = meta.ID
		}
		started := resp.StartedAt
		if started.IsZero() {
			started = meta.StartedAt
		}
		workspaceMode := NormalizeWorkspaceMode(resp.WorkspaceMode)
		if workspaceMode == "" {
			workspaceMode = NormalizeWorkspaceMode(meta.WorkspaceMode)
		}
		live = append(live, Info{
			ID:                 id,
			PID:                pid,
			Root:               CanonicalPath(root),
			ConfigPath:         CanonicalPath(meta.ConfigPath),
			SocketPath:         sockPath,
			MetaPath:           metaPath,
			Attached:           resp.Attached,
			OpenDocs:           resp.OpenDocs,
			DirtyDocs:          resp.DirtyDocs,
			Terminals:          resp.Terminals,
			ForwardedPorts:     resp.ForwardedPorts,
			ActiveAgents:       resp.ActiveAgents,
			PendingPermissions: resp.PendingPermissions,
			PendingReviews:     resp.PendingReviews,
			WorkspaceMode:      workspaceMode,
			ActiveLanes:        resp.ActiveLanes,
			RunningLanes:       resp.RunningLanes,
			StartedAt:          started,
			LastAttachedAt:     meta.LastAttachedAt,
			Version:            meta.Version,
			ProtocolVersion:    resp.ProtocolVersion,
			SafeShutdown:       resp.SafeShutdown,
			IdleShutdown:       resp.IdleShutdown,
		})
	}
	// Clean up orphaned sockets that have no matching metadata file.
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".sock") || knownSocks[name] {
			continue
		}
		if info, err := entry.Info(); err == nil && time.Since(info.ModTime()) > 5*time.Second {
			sockPath := filepath.Join(dir, name)
			if _, pingErr := Ping(sockPath, 150*time.Millisecond); pingErr != nil {
				_ = os.Remove(sockPath)
			}
		}
	}
	sort.Slice(live, func(i, j int) bool {
		if live[i].Root != live[j].Root {
			return live[i].Root < live[j].Root
		}
		return live[i].StartedAt.Before(live[j].StartedAt)
	})
	return live, nil
}

// FindBestMatch returns the live daemon whose Root equals targetDir or is the
// nearest ancestor directory of targetDir.
func FindBestMatch(list []Info, targetDir string) (Info, bool) {
	target := CanonicalPath(targetDir)
	if target == "" {
		return Info{}, false
	}
	var best Info
	bestLen := -1
	found := false
	for _, info := range list {
		if info.ProtocolVersion != 0 && info.ProtocolVersion != ProtocolVersion {
			continue
		}
		root := CanonicalPath(info.Root)
		if !IsPathWithin(root, target) {
			continue
		}
		rootLen := len(root)
		if !found || rootLen > bestLen {
			best, bestLen, found = info, rootLen, true
			continue
		}
		if rootLen == bestLen {
			bestTime := best.LastAttachedAt
			if bestTime.IsZero() {
				bestTime = best.StartedAt
			}
			curTime := info.LastAttachedAt
			if curTime.IsZero() {
				curTime = info.StartedAt
			}
			if curTime.After(bestTime) {
				best = info
			}
		}
	}
	return best, found
}

// StopDaemon gracefully stops a daemon via RPC. When force is false, an explicit
// refusal (e.g. unsaved changes or an older daemon without safe-shutdown support),
// a pre-commit timeout, or an unreachable socket skips SIGTERM fallback so unsaved
// buffers are never silently discarded.
func StopDaemon(info Info, force bool, timeout time.Duration) error {
	return stopDaemonWithOptions(info, force, false, timeout)
}

// StopIdleDaemon stops a daemon only if it advertises IdleShutdown and has no
// attached client, no running terminals, and no unsaved edits, refusing
// atomically on the daemon before exit.
func StopIdleDaemon(info Info, timeout time.Duration) error {
	if info.ProtocolVersion != 0 && !info.IdleShutdown {
		return &ShutdownRefusedError{
			Message: fmt.Sprintf("cannot safely idle-stop older daemon for %s: daemon does not support atomic idle-shutdown checks; stop manually with 'sunbook --kill-daemon'", info.Root),
		}
	}
	if info.DirtyDocs > 0 {
		return &UnsavedChangesError{Root: info.Root, DirtyDocs: info.DirtyDocs}
	}
	if info.Attached {
		return &ShutdownRefusedError{
			Message: fmt.Sprintf("cannot stop active daemon for %s: client terminal is currently attached", info.Root),
		}
	}
	if info.Terminals > 0 {
		return &ShutdownRefusedError{
			Message: fmt.Sprintf("cannot stop active daemon for %s: %d running terminal(s)", info.Root, info.Terminals),
		}
	}
	if info.ForwardedPorts > 0 {
		return &ShutdownRefusedError{
			Message: fmt.Sprintf("cannot stop active daemon for %s: %d forwarded port(s)", info.Root, info.ForwardedPorts),
		}
	}
	if info.ActiveAgents > 0 || info.PendingPermissions > 0 || info.RunningLanes > 0 {
		return &ShutdownRefusedError{
			Message: activeWorkRefusalMessage(info.Root, info.ActiveAgents, info.PendingPermissions, info.RunningLanes),
		}
	}
	return stopDaemonWithOptions(info, false, true, timeout)
}

func activeWorkRefusalMessage(root string, activeAgents, pendingPermissions, runningLanes int) string {
	if runningLanes <= 0 {
		return fmt.Sprintf("cannot stop active daemon for %s: %d active ACP agent(s), %d pending permission(s)", root, activeAgents, pendingPermissions)
	}
	if activeAgents == 0 && pendingPermissions == 0 {
		return fmt.Sprintf("cannot stop active daemon for %s: %d running ADE lane(s)", root, runningLanes)
	}
	return fmt.Sprintf("cannot stop active daemon for %s: %d active ACP agent(s), %d pending permission(s), %d running ADE lane(s)", root, activeAgents, pendingPermissions, runningLanes)
}

func stopDaemonWithOptions(info Info, force, idleOnly bool, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = shutdownTimeout
	}
	reqErr := requestShutdownWithOptions(info.SocketPath, force, idleOnly, minDuration(timeout, 2500*time.Millisecond))
	if reqErr != nil {
		if errors.Is(reqErr, ErrUnsavedChanges) || errors.Is(reqErr, ErrShutdownRefused) || errors.Is(reqErr, ErrShutdownTimeout) {
			return reqErr
		}
		if errors.Is(reqErr, ErrShutdownInProgress) {
			// Shutdown already committed on the daemon; wait for exit below.
			reqErr = nil
		}
	}
	if reqErr != nil {
		if !processAlive(info.PID) {
			RemoveFiles(info.SocketPath, info.MetaPath)
			return nil
		}
		if !force {
			if info.DirtyDocs > 0 {
				return &UnsavedChangesError{
					Root:      info.Root,
					DirtyDocs: info.DirtyDocs,
				}
			}
			return fmt.Errorf("could not gracefully stop daemon %s (pid %d): %w (retry with --force to terminate)", info.ID, info.PID, reqErr)
		}
	} else {
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			if !processAlive(info.PID) {
				RemoveFiles(info.SocketPath, info.MetaPath)
				return nil
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	if err := terminateProcess(info.PID); err != nil && processAlive(info.PID) {
		return err
	}
	killDeadline := time.Now().Add(time.Second)
	for time.Now().Before(killDeadline) {
		if !processAlive(info.PID) {
			RemoveFiles(info.SocketPath, info.MetaPath)
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	if processAlive(info.PID) {
		return fmt.Errorf("daemon %s (pid %d) did not exit", info.ID, info.PID)
	}
	RemoveFiles(info.SocketPath, info.MetaPath)
	return nil
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}
