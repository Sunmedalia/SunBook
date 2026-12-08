package ui

import (
	"context"
	"crypto/ed25519"
	"net/http"

	"sunbook/internal/updater"
)

// updaterState owns all self-update check, download, apply, and daemon-restart
// state previously flattened onto App.
type updaterState struct {
	cancel       context.CancelFunc
	generation   uint64
	loading      bool
	applying     bool
	progress     updater.Progress
	errMsg       string
	release      *updater.Release
	releaseFresh bool
	applied      *updater.ApplyResult
	daemons      []DaemonInfo
	httpClient   *http.Client
	repoURL      string
	goos         string
	goarch       string
	execPath     string
	execDisplay  string
	preflightErr error
	pubKey       ed25519.PublicKey
	verifyFn     func(context.Context, string, string) error
}

func (u *updaterState) close() {
	if u.cancel != nil {
		u.cancel()
		u.cancel = nil
	}
}
