package ui

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	"sunbook/internal/remote/askpass"
	"sunbook/internal/remote/server"
	"sunbook/internal/remote/sshcfg"
	"sunbook/internal/remote/sshclient"
	"sunbook/internal/workspace"
)

func newRemoteTestScreen(t *testing.T, w, h int) tcell.Screen {
	t.Helper()
	mt := vt.NewMockTerm(vt.MockOptSize{X: vt.Col(w), Y: vt.Row(h)})
	screen, err := tcell.NewTerminfoScreenFromTty(mt)
	if err != nil {
		t.Fatal(err)
	}
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { screen.Fini() })
	return screen
}

func TestRemoteStatusBadgeAndSidebar(t *testing.T) {
	dir := t.TempDir()
	sshCfgPath := filepath.Join(dir, "ssh_config")
	if err := os.WriteFile(sshCfgPath, []byte(`
Host devbox
  HostName 10.0.0.10
  User alice
  Port 2222

Host gpu-node
  HostName 10.0.0.20
  User bob
  ProxyJump bastion
`), 0600); err != nil {
		t.Fatal(err)
	}

	s := newRemoteTestScreen(t, 110, 30)
	cfg := config.Default()
	cfg.SSH.ConfigFile = sshCfgPath
	cfg.SSH.RecentTargets = []config.SSHRecentTarget{
		{Host: "devbox", Path: "/srv/app"},
	}

	a, err := New(s, cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	// Local mode shows bottom-left >< badge and clicking opens Remote-SSH menu.
	a.draw()
	_, h := s.Size()
	statusLine := screenRowText(a, h-1)
	if !strings.Contains(statusLine, "><") {
		t.Fatalf("status bar missing local remote badge: %q", statusLine)
	}
	var remoteBtn *button
	for i := range a.buttons {
		if a.buttons[i].Command == "remote.menu" {
			remoteBtn = &a.buttons[i]
			break
		}
	}
	if remoteBtn == nil {
		t.Fatal("remote.menu status bar button not registered")
	}
	a.execute("remote.menu")
	if a.modal == nil || a.modal.Title != "Remote-SSH" {
		t.Fatalf("expected Remote-SSH menu modal, got %+v", a.modal)
	}
	a.dismissModal()

	// Activity Bar Remote view loads ~/.ssh/config hosts and filters cleanly.
	a.execute("remote.sidebar")
	if !a.sidebar || a.sidebarView != "Remote" || a.focus != "remote" {
		t.Fatalf("expected Remote sidebar focus, got sidebar=%v view=%q focus=%q", a.sidebar, a.sidebarView, a.focus)
	}
	a.draw()
	rows := a.remoteRows()
	foundDevbox, foundGPU := false, false
	for _, r := range rows {
		if r.Kind == "host" && r.Host == "devbox" {
			foundDevbox = true
		}
		if r.Kind == "host" && r.Host == "gpu-node" {
			foundGPU = true
		}
	}
	if !foundDevbox || !foundGPU {
		t.Fatalf("expected both devbox and gpu-node in remote sidebar rows: %+v", rows)
	}

	// Filter narrows hosts to gpu-node.
	a.setRemoteFilter("gpu")
	filtered := a.remoteRows()
	for _, r := range filtered {
		if r.Kind == "host" && r.Host == "devbox" {
			t.Fatalf("filter 'gpu' should have excluded devbox: %+v", filtered)
		}
	}
}

func TestRemoteAskpassModalSecretAndHostKey(t *testing.T) {
	dir := t.TempDir()
	s := newRemoteTestScreen(t, 100, 30)
	a, err := New(s, config.Default(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	r := a.ensureRemote()
	r.connectSeq = 1
	r.connecting = true
	r.connectHost = "devbox"

	// 1. Password prompt opens secret modal and returns submitted password.
	done := make(chan struct {
		ans string
		ok  bool
	}, 1)
	go func() {
		ans, ok := a.handleSSHAskpass(context.Background(), 1, "devbox", askpass.ClassifyPrompt("alice@devbox's password:"))
		done <- struct {
			ans string
			ok  bool
		}{ans, ok}
	}()

	// Drain UI update posted by handleSSHAskpass.
	select {
	case fn := <-a.updates:
		fn()
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for askpass modal")
	}
	if a.modal == nil || !a.modal.Secret || !strings.Contains(a.modal.Title, "SSH Password") {
		t.Fatalf("expected secret password modal, got %+v", a.modal)
	}
	a.modal.Input = "hunter2"
	a.modalAccept()

	res := <-done
	if !res.ok || res.ans != "hunter2" {
		t.Fatalf("unexpected askpass reply: %+v", res)
	}

	// 2. Host key confirmation cancelled via Esc returns accepted=false.
	done2 := make(chan bool, 1)
	go func() {
		_, ok := a.handleSSHAskpass(context.Background(), 1, "devbox", askpass.ClassifyPrompt("Are you sure you want to continue connecting (yes/no/[fingerprint])?"))
		done2 <- ok
	}()
	select {
	case fn := <-a.updates:
		fn()
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for hostkey modal")
	}
	if a.modal == nil || a.modal.Secret || !strings.Contains(a.modal.Title, "Host Key") {
		t.Fatalf("expected host key verification modal, got %+v", a.modal)
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", tcell.ModNone))
	if ok := <-done2; ok {
		t.Fatal("expected Esc to reject host key prompt")
	}
}

func TestRemoteWorkspaceTrustAndSessionIsolation(t *testing.T) {
	if !isPathWithin("ssh://devbox/srv/app", "ssh://devbox/srv/app/sub") {
		t.Fatal("expected remote subfolder to be within trusted remote folder")
	}
	if isPathWithin("ssh://devbox/srv/app", "ssh://otherbox/srv/app") {
		t.Fatal("trust must not leak across different SSH hosts")
	}
	if isPathWithin("ssh://devbox/srv/app", "/srv/app") || isPathWithin("/srv/app", "ssh://devbox/srv/app") {
		t.Fatal("trust must not leak between local and remote paths")
	}
}

func TestRemoteBackendInAppEditingAndDisconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	sockDir, err := os.MkdirTemp("", "sb-ui-rem-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "s.sock")

	srv, err := server.Start(ctx, server.Options{
		SocketPath:   sockPath,
		Version:      "0.4.0",
		BuildID:      "0.4.0-ui-test",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := sshclient.NewRemoteBackendFromConn(ctx, conn, srv.Token(), "0.4.0-ui-test", workspace.Target{
		IsRemote:    true,
		Host:        "devbox",
		DisplayHost: "devbox",
	})
	if err != nil {
		t.Fatal(err)
	}

	localDir := t.TempDir()
	remoteDir := t.TempDir()
	remoteFile := filepath.Join(remoteDir, "note.txt")
	if err := os.WriteFile(remoteFile, []byte("from remote\n"), 0644); err != nil {
		t.Fatal(err)
	}

	s := newRemoteTestScreen(t, 120, 32)
	cfg := config.Default()
	cfg.RestoreSession = false
	a, err := New(s, cfg, localDir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	a.activateRemoteBackend(rb, sshcfg.Target{Host: "devbox", Path: remoteFile}, true)
	if !a.isRemote() {
		t.Fatal("expected app to be in remote mode")
	}
	if a.view().Doc.Buffer.String() != "from remote\n" {
		t.Fatalf("expected remote file content, got %q", a.view().Doc.Buffer.String())
	}

	a.draw()
	_, h := s.Size()
	statusLine := screenRowText(a, h-1)
	if !strings.Contains(statusLine, "SSH: devbox") {
		t.Fatalf("status bar missing SSH: devbox badge: %q", statusLine)
	}

	// Edit & save over RemoteBackend.
	a.view().Insert("edited ")
	a.changed(a.view().Doc)
	a.save(a.view().Doc, nil)
	got, err := os.ReadFile(remoteFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "edited from remote\n" {
		t.Fatalf("remote save wrote %q, want %q", string(got), "edited from remote\n")
	}

	// Disconnect returns to local workspace cleanly.
	a.disconnectRemote()
	if a.isRemote() {
		t.Fatal("expected app to return to local mode after disconnect")
	}
}

func TestRemoteSessionRoundTripLocalSSHLocal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	sockDir, err := os.MkdirTemp("/tmp", "sb-ui-sess-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "s.sock")

	srv, err := server.Start(ctx, server.Options{
		SocketPath:   sockPath,
		Version:      "0.4.0",
		BuildID:      "0.4.0-sess-test",
		IdleTimeout:  30 * time.Second,
		SkipEnvProbe: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	dialRemote := func() *sshclient.RemoteBackend {
		t.Helper()
		conn, err := net.Dial("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		rb, err := sshclient.NewRemoteBackendFromConn(ctx, conn, srv.Token(), "0.4.0-sess-test", workspace.Target{
			IsRemote:    true,
			Host:        "devbox",
			DisplayHost: "devbox",
		})
		if err != nil {
			t.Fatal(err)
		}
		return rb
	}

	localDir := t.TempDir()
	if real, err := filepath.EvalSymlinks(localDir); err == nil {
		localDir = real
	}
	remoteDir := t.TempDir()
	if real, err := filepath.EvalSymlinks(remoteDir); err == nil {
		remoteDir = real
	}
	alphaPath := filepath.Join(localDir, "alpha.txt")
	betaPath := filepath.Join(localDir, "beta.txt")
	remoteFile := filepath.Join(remoteDir, "remote.txt")
	if err := os.WriteFile(alphaPath, []byte("alpha line one\nalpha line two\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(betaPath, []byte("beta first line\nbeta second line\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(remoteFile, []byte("remote file contents\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfgDir := t.TempDir()
	cfg := config.Default()
	cfg.FilePath = filepath.Join(cfgDir, "config.json")
	cfg.RestoreSession = true

	s := newRemoteTestScreen(t, 120, 32)
	a, err := New(s, cfg, localDir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	// Open two local tabs with distinct cursor positions and leave beta.txt active.
	if err := a.open(alphaPath); err != nil {
		t.Fatal(err)
	}
	a.view().Set(7, false)
	if err := a.open(betaPath); err != nil {
		t.Fatal(err)
	}
	a.view().Set(13, false)

	localSessPath := sessionFilePath(cfg.FilePath, a.workspace().SessionKey(localDir))

	// Connect to SSH: outgoing local session must be saved under the local backend key
	// (and NOT written under ssh://devbox:<localDir>).
	rb1 := dialRemote()
	bogusRemoteLocalKeyPath := sessionFilePath(cfg.FilePath, rb1.SessionKey(localDir))
	remoteSessPath := sessionFilePath(cfg.FilePath, rb1.SessionKey(remoteDir))

	a.activateRemoteBackend(rb1, sshcfg.Target{Host: "devbox", Path: remoteDir}, true)
	if !a.isRemote() {
		t.Fatal("expected app to enter remote mode")
	}
	if _, err := os.Stat(localSessPath); err != nil {
		t.Fatalf("expected local session file at %s after switching to SSH: %v", localSessPath, err)
	}
	if _, err := os.Stat(bogusRemoteLocalKeyPath); !os.IsNotExist(err) {
		t.Fatalf("unexpected session file created under new SSH backend for outgoing local root: %s", bogusRemoteLocalKeyPath)
	}

	// Open a remote file and move its cursor.
	if err := a.open(remoteFile); err != nil {
		t.Fatal(err)
	}
	a.view().Set(9, false)

	// Disconnect back to local: outgoing SSH session must be saved once under the SSH key,
	// and the original local tabs + active tab + cursors must be restored.
	a.disconnectRemote()
	if a.isRemote() {
		t.Fatal("expected app to return to local mode")
	}
	if _, err := os.Stat(remoteSessPath); err != nil {
		t.Fatalf("expected remote session file at %s after disconnecting: %v", remoteSessPath, err)
	}
	if len(a.docs) != 2 {
		t.Fatalf("expected 2 restored local tabs, got %d", len(a.docs))
	}
	if a.view().Doc.Path != betaPath {
		t.Fatalf("expected restored active tab %q, got %q", betaPath, a.view().Doc.Path)
	}
	if a.view().Head() != 13 {
		t.Fatalf("expected restored cursor on beta.txt = 13, got %d", a.view().Head())
	}
	var alphaDocFound bool
	for _, d := range a.docs {
		if d.Path == alphaPath {
			alphaDocFound = true
			a.activate(d)
			if a.view().Head() != 7 {
				t.Fatalf("expected restored cursor on alpha.txt = 7, got %d", a.view().Head())
			}
		}
	}
	if !alphaDocFound {
		t.Fatalf("expected %q to be restored in local tabs", alphaPath)
	}

	// Reconnecting to SSH restores the saved remote session tab and cursor too.
	rb2 := dialRemote()
	a.activateRemoteBackend(rb2, sshcfg.Target{Host: "devbox", Path: remoteDir}, true)
	if a.view().Doc.Path != remoteFile || a.view().Head() != 9 {
		t.Fatalf("expected restored remote tab %q at cursor 9, got %q at %d", remoteFile, a.view().Doc.Path, a.view().Head())
	}
}
