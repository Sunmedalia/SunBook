package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type managed struct {
	entry   Entry
	state   State
	runtime *runtime
}
type Manager struct {
	Directory string
	Changes   chan struct{}
	ctx       context.Context
	cancel    context.CancelFunc
	control   sync.Mutex
	mu        sync.Mutex
	plugins   map[string]*managed
	closed    bool
}

func NewManager(parent context.Context, dir string) *Manager {
	ctx, cancel := context.WithCancel(parent)
	if absolute, err := filepath.Abs(dir); err == nil {
		dir = absolute
	}
	return &Manager{Directory: dir, Changes: make(chan struct{}, 1), ctx: ctx, cancel: cancel, plugins: make(map[string]*managed)}
}
func (m *Manager) changed() {
	select {
	case m.Changes <- struct{}{}:
	default:
	}
}
func stopRuntime(r *runtime) {
	if r == nil {
		return
	}
	r.cancel()
	select {
	case <-r.done:
	case <-time.After(time.Second):
	}
}
func (m *Manager) Refresh(preferences map[string]Preference) error {
	m.control.Lock()
	defer m.control.Unlock()
	return m.refresh(preferences)
}
func (m *Manager) refresh(preferences map[string]Preference) error {
	entries, err := Discover(m.Directory)
	if err != nil {
		return err
	}
	next := make(map[string]*managed)
	var stop []*runtime
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("plugin manager stopped")
	}
	for _, entry := range entries {
		id := entry.Manifest.ID
		pref := preferences[id]
		state := Disabled
		if entry.Error != "" {
			state = Invalid
		} else if pref.Enabled && pref.Fingerprint != entry.Fingerprint {
			state = Review
		} else if pref.Enabled {
			if entry.Manifest.IsDeclarative() {
				state = Ready
			} else {
				state = Starting
			}
		}
		old := m.plugins[id]
		if old != nil && old.runtime != nil && state == Starting && old.entry.Fingerprint == entry.Fingerprint {
			next[id] = old
			continue
		}
		if old != nil && entry.Manifest.IsDeclarative() && state == Ready && old.state == Ready && old.entry.Fingerprint == entry.Fingerprint {
			next[id] = old
			continue
		}
		next[id] = &managed{entry: entry, state: state}
	}
	for id, pref := range preferences {
		if pref.Enabled && next[id] == nil && identifier.MatchString(id) {
			next[id] = &managed{entry: Entry{Directory: filepath.Join(m.Directory, id), Manifest: Manifest{ID: id, Name: id}, Error: "Enabled plugin folder is missing; reinstall or disable it"}, state: Invalid}
		}
	}
	for id, old := range m.plugins {
		if old.runtime != nil && next[id] != old {
			stop = append(stop, old.runtime)
		}
	}
	m.plugins = next
	m.mu.Unlock()
	m.changed()
	for _, r := range stop {
		stopRuntime(r)
	}
	m.mu.Lock()
	if !m.closed {
		for _, p := range m.plugins {
			if p.state == Starting && p.runtime == nil {
				p.runtime = newRuntime(m.ctx, p.entry, m.changed)
			}
		}
	}
	m.mu.Unlock()
	m.changed()
	return nil
}
func (m *Manager) Snapshot() []Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]Status, 0, len(m.plugins))
	for _, p := range m.plugins {
		status := Status{Entry: p.entry, State: p.state, Error: p.entry.Error}
		if p.runtime != nil {
			status = p.runtime.snapshot()
		}
		result = append(result, status)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Entry.Manifest.ID < result[j].Entry.Manifest.ID })
	return result
}
func (m *Manager) Invoke(ctx context.Context, id string, inv Invocation) (Result, error) {
	m.mu.Lock()
	p := m.plugins[id]
	var r *runtime
	if p != nil {
		r = p.runtime
	}
	m.mu.Unlock()
	if r == nil {
		return Result{}, errors.New("plugin is not enabled or requires review")
	}
	declared := false
	for _, c := range r.entry.Manifest.Commands {
		if c.ID == inv.Command {
			declared = true
			break
		}
	}
	if !declared {
		return Result{}, errors.New("plugin command is not declared")
	}
	if !r.entry.Manifest.Allows(ReadDocument) || r.entry.Manifest.IsSettingsTest(inv.Command) {
		inv.Document = nil
	}
	if !r.entry.Manifest.Allows(WriteTerminal) || r.entry.Manifest.IsSettingsTest(inv.Command) {
		inv.Terminals = nil
	}
	if !r.entry.Manifest.Allows(SystemMetrics) || r.entry.Manifest.IsSettingsTest(inv.Command) {
		inv.HostMetrics = nil
		inv.HostMetricsError = ""
	}
	if !r.entry.Manifest.Allows(Network) {
		inv.NetworkProxy = ""
	}
	inv.InlineCompletion = nil
	values, err := r.entry.Manifest.ResolveSettings(inv.Settings)
	if err != nil {
		return Result{}, err
	}
	inv.Settings = values
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return r.invoke(ctx, inv)
}

// InvokeStatusBar runs a declared status bar refresh command without document
// or terminal payloads, using a shorter timeout and without queueing behind
// active commands.
func (m *Manager) InvokeStatusBar(ctx context.Context, id, command string, settings map[string]any) (Result, error) {
	return m.InvokeStatusBarWithContext(ctx, id, Invocation{
		Command:  command,
		Settings: settings,
	})
}

// InvokeStatusBarWithContext runs a declared status bar refresh command with
// optional workspace context and host metrics (when permitted), stripping
// document, terminal, inline completion, and network proxy payloads.
func (m *Manager) InvokeStatusBarWithContext(ctx context.Context, id string, inv Invocation) (Result, error) {
	m.mu.Lock()
	p := m.plugins[id]
	var r *runtime
	if p != nil {
		r = p.runtime
	}
	m.mu.Unlock()
	if r == nil {
		return Result{}, errors.New("plugin is not enabled or requires review")
	}
	if !r.entry.Manifest.IsStatusBarCommand(inv.Command) {
		return Result{}, errors.New("status bar command is not declared")
	}
	values, err := r.entry.Manifest.ResolveSettings(inv.Settings)
	if err != nil {
		return Result{}, err
	}
	inv.Settings = values
	inv.Document = nil
	inv.Terminals = nil
	inv.InlineCompletion = nil
	inv.NetworkProxy = ""
	if !r.entry.Manifest.Allows(SystemMetrics) {
		inv.HostMetrics = nil
		inv.HostMetricsError = ""
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return r.invokeStatusBar(ctx, inv)
}

// InvokePopoverRefreshWithContext quietly refreshes an open plugin popover
// without flipping plugin Busy state or queueing behind active commands.
func (m *Manager) InvokePopoverRefreshWithContext(ctx context.Context, id string, inv Invocation) (Result, error) {
	m.mu.Lock()
	p := m.plugins[id]
	var r *runtime
	if p != nil {
		r = p.runtime
	}
	m.mu.Unlock()
	if r == nil {
		return Result{}, errors.New("plugin is not enabled or requires review")
	}
	declared := false
	for _, c := range r.entry.Manifest.Commands {
		if c.ID == inv.Command {
			declared = true
			break
		}
	}
	if !declared || r.entry.Manifest.IsSettingsTest(inv.Command) {
		return Result{}, errors.New("popover refresh command is not declared")
	}
	values, err := r.entry.Manifest.ResolveSettings(inv.Settings)
	if err != nil {
		return Result{}, err
	}
	inv.Settings = values
	if !r.entry.Manifest.Allows(ReadDocument) {
		inv.Document = nil
	}
	inv.Terminals = nil
	inv.InlineCompletion = nil
	if !r.entry.Manifest.Allows(SystemMetrics) {
		inv.HostMetrics = nil
		inv.HostMetricsError = ""
	}
	if !r.entry.Manifest.Allows(Network) {
		inv.NetworkProxy = ""
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return r.invokePopoverRefresh(ctx, inv)
}

// InvokeInlineCompletion runs a declared inline completion command with a
// bounded cursor window (never full document snapshots or terminal metadata),
// using a short timeout and returning ErrPluginBusy instead of queueing behind
// explicit user commands.
func (m *Manager) InvokeInlineCompletion(ctx context.Context, id, command string, settings map[string]any, req InlineCompletionContext) (Result, error) {
	reqCopy := req
	return m.InvokeInlineCompletionWithContext(ctx, id, Invocation{
		Command:          command,
		Settings:         settings,
		InlineCompletion: &reqCopy,
	})
}

// InvokeInlineCompletionWithContext runs a declared inline completion command
// with optional workspace context and network proxy (when permitted).
func (m *Manager) InvokeInlineCompletionWithContext(ctx context.Context, id string, inv Invocation) (Result, error) {
	m.mu.Lock()
	p := m.plugins[id]
	var r *runtime
	if p != nil {
		r = p.runtime
	}
	m.mu.Unlock()
	if r == nil {
		return Result{}, errors.New("plugin is not enabled or requires review")
	}
	if !r.entry.Manifest.Allows(InlineCompletion) {
		return Result{}, errors.New("plugin lacks completion.inline permission")
	}
	if !r.entry.Manifest.IsInlineCompletionCommand(inv.Command) {
		return Result{}, errors.New("inline completion command is not declared")
	}
	if inv.InlineCompletion == nil {
		return Result{}, errors.New("inline completion context is required")
	}
	values, err := r.entry.Manifest.ResolveSettings(inv.Settings)
	if err != nil {
		return Result{}, err
	}
	reqCopy := *inv.InlineCompletion
	inv.Settings = values
	inv.Document = nil
	inv.Terminals = nil
	inv.HostMetrics = nil
	inv.HostMetricsError = ""
	if !r.entry.Manifest.Allows(Network) {
		inv.NetworkProxy = ""
	}
	inv.InlineCompletion = &reqCopy
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return r.invokeInlineCompletion(ctx, inv)
}
func (m *Manager) Restart(id string) error {
	m.control.Lock()
	defer m.control.Unlock()
	m.mu.Lock()
	p := m.plugins[id]
	if m.closed || p == nil {
		m.mu.Unlock()
		return errors.New("enable and review the plugin before restarting")
	}
	if p.entry.Manifest.IsDeclarative() {
		state := p.state
		m.mu.Unlock()
		if state != Ready {
			return errors.New("enable and review the plugin before restarting")
		}
		m.changed()
		return nil
	}
	if p.runtime == nil {
		m.mu.Unlock()
		return errors.New("enable and review the plugin before restarting")
	}
	old := p.runtime
	p.runtime = nil
	p.state = Starting
	m.mu.Unlock()
	stopRuntime(old)
	m.mu.Lock()
	if !m.closed {
		p.runtime = newRuntime(m.ctx, p.entry, m.changed)
	}
	m.mu.Unlock()
	m.changed()
	return nil
}
func (m *Manager) Close() {
	m.cancel()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	var all []*runtime
	for _, p := range m.plugins {
		if p.runtime != nil {
			all = append(all, p.runtime)
		}
	}
	m.mu.Unlock()
	for _, r := range all {
		r.cancel()
	}
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	for _, r := range all {
		select {
		case <-r.done:
		case <-deadline.C:
			return
		}
	}
}

// Check starts a local plugin only when explicitly invoked by the developer.
// It validates the API handshake and health response without executing commands.
func Check(ctx context.Context, dir string) error {
	entry, err := ReadManifest(dir)
	if err != nil {
		return err
	}
	if entry.Manifest.IsDeclarative() {
		for _, ls := range entry.Manifest.LanguageServers {
			if _, err := ls.Resolve(entry.Directory, nil, entry.Manifest); err != nil {
				return err
			}
		}
		return nil
	}
	p, err := startWorkerWithContext(ctx, entry)
	if err != nil {
		return err
	}
	defer p.stop()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var hello struct {
		ProtocolVersion int `json:"protocolVersion"`
	}
	if err = p.call(ctx, "initialize", map[string]any{"protocolVersion": ProtocolVersion, "host": "SunBook"}, &hello); err != nil {
		return err
	}
	if hello.ProtocolVersion != ProtocolVersion {
		return fmt.Errorf("API mismatch: got %d, expected %d", hello.ProtocolVersion, ProtocolVersion)
	}
	return p.ping(ctx)
}
func (m *Manager) validateInstallSource(source string) (string, Entry, error) {
	source, err := filepath.Abs(source)
	if err != nil {
		return "", Entry{}, err
	}
	source, err = filepath.EvalSymlinks(source)
	if err != nil {
		return "", Entry{}, err
	}
	entry, err := ReadManifest(source)
	if err != nil {
		return "", Entry{}, err
	}
	if rel, e := filepath.Rel(source, m.Directory); e == nil && (rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return "", Entry{}, errors.New("plugin source cannot contain its installation directory")
	}
	return source, entry, nil
}

func (m *Manager) stagePackage(source string, entry Entry, tempPrefix string) (string, error) {
	if err := os.MkdirAll(m.Directory, 0700); err != nil {
		return "", err
	}
	temp, err := os.MkdirTemp(m.Directory, tempPrefix)
	if err != nil {
		return "", err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(temp)
		}
	}()
	count := 0
	var size int64
	err = filepath.WalkDir(source, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if m.ctx.Err() != nil {
			return m.ctx.Err()
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
			return errors.New("plugin package must contain only regular files and directories")
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(temp, rel), 0700)
		}
		count++
		if count > 1000 || info.Size() > 64*1024*1024-size {
			return errors.New("plugin package exceeds 1000 files or 64 MiB")
		}
		copied, err := copyPluginFile(path, filepath.Join(temp, rel), info.Mode().Perm(), 64*1024*1024-size)
		size += copied
		return err
	})
	if err != nil {
		return "", err
	}
	// Reject a source that changed while copying. Directory access bits are not
	// part of approval, so the private installation root can remain mode 0700.
	fingerprint, err := packageFingerprint(temp)
	if err != nil {
		return "", err
	}
	if fingerprint != entry.Fingerprint {
		return "", errors.New("plugin package changed during installation; try again")
	}
	cleanup = false
	return temp, nil
}

func (m *Manager) Install(source string) (string, error) {
	m.control.Lock()
	defer m.control.Unlock()
	source, entry, err := m.validateInstallSource(source)
	if err != nil {
		return "", err
	}
	target := filepath.Join(m.Directory, entry.Manifest.ID)
	if _, err = os.Lstat(target); !os.IsNotExist(err) {
		return "", errors.New("plugin already installed; disable and remove it before installing an update")
	}
	temp, err := m.stagePackage(source, entry, ".install-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(temp)
	if err = os.Rename(temp, target); err != nil {
		return "", err
	}
	return entry.Manifest.ID, nil
}

var renamePluginPath = renamePluginDir

// Update atomically replaces an already-installed plugin directory with a
// validated package from source. Any running worker for the plugin is stopped
// only after the new package is staged and verified; on rename failure the
// previous directory and plugin state (and active worker, if not quarantined)
// are restored, and if rollback itself fails the backup directory is preserved.
func (m *Manager) Update(source string) (string, error) {
	m.control.Lock()
	defer m.control.Unlock()
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return "", errors.New("plugin manager stopped")
	}
	source, entry, err := m.validateInstallSource(source)
	if err != nil {
		return "", err
	}
	target := filepath.Join(m.Directory, entry.Manifest.ID)
	info, err := os.Lstat(target)
	if os.IsNotExist(err) {
		return "", errors.New("plugin is not installed; install it instead")
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("plugin directory is not a regular directory")
	}
	temp, err := m.stagePackage(source, entry, ".update-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(temp)
	backupRoot, err := os.MkdirTemp(m.Directory, ".backup-*")
	if err != nil {
		return "", err
	}
	keepBackup := false
	defer func() {
		if !keepBackup {
			_ = os.RemoveAll(backupRoot)
		}
	}()
	backupTarget := filepath.Join(backupRoot, entry.Manifest.ID)

	id := entry.Manifest.ID
	var (
		hadManaged bool
		oldState   State
		oldRuntime *runtime
		wasActive  bool
	)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return "", errors.New("plugin manager stopped")
	}
	if p := m.plugins[id]; p != nil {
		hadManaged = true
		oldState = p.state
		oldRuntime = p.runtime
		if oldRuntime != nil {
			rtState := oldRuntime.snapshot().State
			oldState = rtState
			wasActive = rtState != Quarantined
		}
		p.runtime = nil
		p.state = Disabled
	}
	m.mu.Unlock()
	stopRuntime(oldRuntime)

	m.mu.Lock()
	closed = m.closed
	m.mu.Unlock()
	if closed {
		return "", errors.New("plugin manager stopped")
	}

	restoreOldState := func() {
		if !hadManaged {
			return
		}
		m.mu.Lock()
		if !m.closed {
			if p := m.plugins[id]; p != nil && p.runtime == nil {
				if wasActive {
					p.state = Starting
					p.runtime = newRuntime(m.ctx, p.entry, m.changed)
				} else {
					p.state = oldState
				}
			}
		}
		m.mu.Unlock()
		m.changed()
	}

	if err = renamePluginPath(target, backupTarget); err != nil {
		restoreOldState()
		return "", err
	}
	if err = renamePluginPath(temp, target); err != nil {
		if rollbackErr := renamePluginPath(backupTarget, target); rollbackErr != nil {
			keepBackup = true
			m.mu.Lock()
			if !m.closed {
				if p := m.plugins[id]; p != nil {
					p.state = Invalid
					p.entry.Error = fmt.Sprintf("plugin update rollback failed; backup preserved at %s", backupTarget)
				}
			}
			m.mu.Unlock()
			m.changed()
			return "", fmt.Errorf("replace plugin %s: %w (rollback failed: %v; backup preserved at %s)", id, err, rollbackErr, backupTarget)
		}
		restoreOldState()
		return "", err
	}
	if realTarget, e := filepath.EvalSymlinks(target); e == nil {
		entry.Directory = realTarget
	} else {
		entry.Directory = target
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return "", errors.New("plugin manager stopped")
	}
	m.plugins[id] = &managed{entry: entry, state: Disabled}
	m.mu.Unlock()
	m.changed()
	return id, nil
}
func (m *Manager) Remove(id string) error {
	m.control.Lock()
	defer m.control.Unlock()
	if id == "" || id == "." || id == ".." || filepath.Base(id) != id || strings.ContainsRune(id, 0) {
		return errors.New("invalid plugin id")
	}
	m.mu.Lock()
	p := m.plugins[id]
	if p == nil {
		m.mu.Unlock()
		return errors.New("plugin not installed")
	}
	if p.runtime != nil || p.state == Ready || p.state == Busy || p.state == Starting || p.state == Restarting {
		m.mu.Unlock()
		return errors.New("disable the plugin before removing it")
	}
	m.mu.Unlock()
	target := filepath.Join(m.Directory, id)
	info, err := os.Lstat(target)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("plugin directory is not a regular directory")
	}
	if err = removeAllPluginDir(target); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.plugins, id)
	m.mu.Unlock()
	m.changed()
	return nil
}
