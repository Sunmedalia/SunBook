package ui

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	"sunbook/internal/text"
	"sunbook/internal/updater"
)

const appUpdateSplitMinWidth = 86

// BuildInfo carries version and build identifiers injected from main.
type BuildInfo struct {
	Version        string
	RawBuildID     string
	ReleaseVersion string
}

var currentBuildInfo = BuildInfo{
	Version:    "0.6.8",
	RawBuildID: "dev",
}

// SetBuildInfo configures the version/build identity displayed by the updater.
func SetBuildInfo(info BuildInfo) {
	if info.Version != "" {
		currentBuildInfo = info
	}
}

func shortSHA256(digest string) string {
	if len(digest) <= 20 {
		return digest
	}
	return digest[:12] + "…" + digest[len(digest)-8:]
}

func shortRepoLabel(repo string) string {
	repo = strings.TrimPrefix(repo, "https://")
	repo = strings.TrimPrefix(repo, "http://")
	return repo
}

type appUpdateAction struct {
	ID       string // "update", "proxy", "refresh", "cancel", "quit", "stop-daemons", "close"
	Label    string
	Primary  bool
	Active   bool
	Disabled bool
	Rect     rect
}

type appUpdateModal struct {
	baseModalContent
	Actions     []appUpdateAction
	DetailRect  rect
	DetailTop   int
	DetailLines int
}

func newAppUpdateModal(detailTop int) *appUpdateModal {
	return &appUpdateModal{
		baseModalContent: baseModalContent{kind: modalKindAppUpdate},
		DetailTop:        detailTop,
	}
}

func (u *appUpdateModal) ResetFrameGeometry() {
	u.Actions = nil
	u.DetailRect = rect{}
}

func (u *appUpdateModal) Layout(_ *App, m *modal, w, h int) modalLayout {
	if m.Compact || w < appUpdateSplitMinWidth {
		return modalLayout{}
	}
	l := computeSplitModalLayout(w, h, 34, 42, 6)
	u.DetailRect = l.RightRect
	return l
}

func (u *appUpdateModal) SuppressInlineBody(_ *App, _ *modal, layout modalLayout) bool {
	return layout.RightRect.W > 0
}

func (u *appUpdateModal) SelectionStyle(a *App, _ *modal, row rect) (tcell.Style, bool) {
	return a.drawFileSelection(row, true), true
}

func (u *appUpdateModal) FormatRowDetail(a *App, _ *modal, it item, _ bool, rowStyle tcell.Style) (string, tcell.Style, bool) {
	detailStyle := rowStyle.Foreground(a.colors.muted)
	switch it.BadgeKind {
	case "ready":
		detailStyle = rowStyle.Foreground(a.colors.success)
	case "update":
		detailStyle = rowStyle.Foreground(a.colors.warning)
	}
	return it.Detail, detailStyle, true
}

func (u *appUpdateModal) RenderRightPane(a *App, m *modal, area rect) {
	a.drawAppUpdatePreview(m, area)
}

func (u *appUpdateModal) HandleKey(a *App, m *modal, e *tcell.EventKey, name string) bool {
	return a.appUpdateKey(m, e, name)
}

func (u *appUpdateModal) HandleMouse(a *App, m *modal, x, y int, fresh bool, wheel int) bool {
	return a.appUpdateMouse(m, x, y, fresh, wheel)
}

func (a *App) appUpdateSplitActive(m *modal, w int) bool {
	return m != nil && m.appUpdate() != nil && !m.Compact && w >= appUpdateSplitMinWidth
}

func (a *App) appUpdaterClient() updater.Updater {
	repo := a.updater.repoURL
	if repo == "" {
		repo = updater.DefaultRepoURL
	}
	return updater.Updater{
		RepoURL:             repo,
		Client:              a.updater.httpClient,
		UseGHProxy:          a.cfg.EffectiveUpdateUseGHProxy(),
		AutoFallbackGHProxy: true,
		GOOS:                a.updater.goos,
		GOARCH:              a.updater.goarch,
		ExecutablePath:      a.updater.execPath,
		ReleasePublicKey:    a.updater.pubKey,
		VerifyBinary:        a.updater.verifyFn,
	}
}

func (a *App) appUpdatePlatform() (string, string) {
	goos := a.updater.goos
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := a.updater.goarch
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	return goos, goarch
}

func (a *App) listBackgroundDaemons() ([]DaemonInfo, error) {
	if a.daemon != nil && a.daemon.ListDaemons != nil {
		return a.daemon.ListDaemons()
	}
	if a.daemonListFn != nil {
		return a.daemonListFn()
	}
	return nil, nil
}

func (a *App) stopIdleBackgroundDaemon(id string) error {
	if a.daemon != nil && a.daemon.StopIdleDaemon != nil {
		return a.daemon.StopIdleDaemon(id)
	}
	if a.daemonStopIdleFn != nil {
		return a.daemonStopIdleFn(id)
	}
	return errors.New("idle daemon shutdown is unavailable")
}

func isOlderUIDaemon(d DaemonInfo, targetVersion string) bool {
	dv := strings.TrimSpace(d.Version)
	if dv == "" || strings.TrimSpace(targetVersion) == "" {
		return true
	}
	return updater.CompareSemver(dv, targetVersion) < 0
}

func (a *App) otherOlderDaemons() []DaemonInfo {
	targetVer := ""
	if a.updater.applied != nil {
		targetVer = a.updater.applied.ToVersion
	}
	selfID := ""
	if a.daemon != nil {
		selfID = a.daemon.SelfID
	}
	var out []DaemonInfo
	for _, d := range a.updater.daemons {
		if selfID != "" && d.ID == selfID {
			continue
		}
		if !isOlderUIDaemon(d, targetVer) {
			continue
		}
		out = append(out, d)
	}
	return out
}

func (a *App) otherIdleOlderDaemons() []DaemonInfo {
	var out []DaemonInfo
	for _, d := range a.otherOlderDaemons() {
		if d.Attached || d.DirtyDocs > 0 || d.Terminals > 0 || !d.IdleShutdown {
			continue
		}
		out = append(out, d)
	}
	return out
}

func (a *App) canInstallCurrentRelease() bool {
	if a.updater.loading || a.updater.applying || a.updater.applied != nil {
		return false
	}
	if a.updater.errMsg != "" || !a.updater.releaseFresh || a.updater.release == nil {
		return false
	}
	if !a.updater.release.ChecksumTrusted {
		return false
	}
	if a.updater.preflightErr != nil {
		return false
	}
	goos, goarch := a.appUpdatePlatform()
	_, supported := a.updater.release.AssetFor(goos, goarch)
	return supported
}

func (a *App) appUpdateSummary() string {
	cur := currentBuildInfo.Version
	if cur == "" {
		cur = "dev"
	}
	if a.updater.applied != nil {
		return fmt.Sprintf("Updated to v%s · restart", a.updater.applied.ToVersion)
	}
	if a.updater.applying {
		return "Updating…"
	}
	if a.updater.releaseFresh && a.updater.release != nil && a.updater.release.HasUpdateFrom(cur) {
		return fmt.Sprintf("v%s → v%s available", cur, a.updater.release.Version)
	}
	return "v" + cur + " · GitHub Releases"
}

func (a *App) openAppUpdater() {
	if a.updater.applied != nil {
		a.refreshAppUpdateDaemonsAsync()
		a.showAppUpdateModal()
		return
	}
	if a.updater.applying {
		a.showAppUpdateModal()
		return
	}
	a.checkForAppUpdates()
}

func (a *App) checkForAppUpdates() {
	if a.updater.applying {
		a.showAppUpdateModal()
		return
	}
	if a.updater.cancel != nil {
		a.updater.cancel()
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.updater.cancel = cancel
	a.updater.generation++
	gen := a.updater.generation
	a.updater.loading = true
	a.updater.releaseFresh = false
	a.updater.errMsg = ""
	u := a.appUpdaterClient()
	a.updater.execDisplay, a.updater.preflightErr = u.InspectExecutablePath()
	a.showAppUpdateModal()
	a.notify("Checking GitHub Releases for SunBook updates…")
	go func() {
		defer cancel()
		rel, err := u.CheckLatest(ctx)
		a.post(func() {
			if gen != a.updater.generation {
				return
			}
			a.updater.loading = false
			a.updater.cancel = nil
			ownModal := a.modal != nil && a.modal.appUpdate() != nil
			if err != nil {
				a.updater.errMsg = err.Error()
				a.updater.releaseFresh = false
				if ownModal {
					a.showAppUpdateModal()
				}
				a.notify("SunBook update check failed: " + err.Error())
				return
			}
			a.updater.errMsg = ""
			relCopy := rel
			a.updater.release = &relCopy
			a.updater.releaseFresh = true
			if ownModal {
				a.showAppUpdateModal()
			} else if rel.HasUpdateFrom(currentBuildInfo.Version) {
				if rel.ChecksumTrusted {
					a.notify(fmt.Sprintf("SunBook %s available (via %s); F1 → SunBook: Check for Updates…", rel.Tag, rel.Route.Label()))
				} else {
					a.notify(fmt.Sprintf("SunBook %s detected via %s (unverified checksum; install blocked)", rel.Tag, rel.Route.Label()))
				}
			}
		})
	}()
}

func (a *App) toggleAppUpdateProxy() {
	if a.updater.applying {
		a.notify("Wait for the active update download to finish or cancel it first")
		return
	}
	enabled := !a.cfg.EffectiveUpdateUseGHProxy()
	if a.cfg.FilePath != "" {
		if err := config.SaveUpdateProxy(a.cfg.FilePath, enabled); err != nil {
			a.showError(err)
			return
		}
	}
	a.cfg.UpdateUseGHProxy = config.BoolPtr(enabled)
	a.notifyConfigChanged()
	if a.updater.applied != nil {
		a.showAppUpdateModal()
		return
	}
	a.checkForAppUpdates()
}

func (a *App) applyAppUpdate(allowSameVersion bool) {
	if a.updater.applying {
		a.notify("A SunBook update is already in progress")
		return
	}
	if a.updater.applied != nil {
		a.showAppUpdateModal()
		return
	}
	if a.updater.loading {
		a.notify("Update check in progress; wait for it to complete")
		return
	}
	if a.updater.errMsg != "" || !a.updater.releaseFresh || a.updater.release == nil {
		a.notify("Refresh GitHub Releases successfully before installing an update")
		return
	}
	rel := *a.updater.release
	if !rel.ChecksumTrusted {
		msg := rel.UntrustedReason
		if msg == "" {
			msg = "Release checksum could not be verified; refusing to install"
		}
		a.notify(msg)
		return
	}
	cur := currentBuildInfo.Version
	cmp := updater.CompareSemver(rel.Version, cur)
	if cmp < 0 || (cmp == 0 && !allowSameVersion) {
		a.notify("SunBook is already up to date (" + rel.Tag + ")")
		return
	}
	goos, goarch := a.appUpdatePlatform()
	if _, ok := rel.AssetFor(goos, goarch); !ok {
		a.notify(fmt.Sprintf("SunBook %s has no prebuilt binary for %s/%s", rel.Tag, goos, goarch))
		return
	}
	u := a.appUpdaterClient()
	u.AllowSameVersion = allowSameVersion
	u.AllowDowngrade = false
	if disp, preErr := u.InspectExecutablePath(); preErr != nil {
		a.updater.execDisplay = disp
		a.updater.preflightErr = preErr
		a.updater.errMsg = preErr.Error()
		a.showAppUpdateModal()
		a.notify(preErr.Error())
		return
	}

	if a.updater.cancel != nil {
		a.updater.cancel()
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.updater.cancel = cancel
	a.updater.generation++
	gen := a.updater.generation
	a.updater.applying = true
	a.updater.errMsg = ""
	a.updater.progress = updater.Progress{Stage: updater.StageDownloading, Total: -1}
	a.showAppUpdateModal()
	a.notify(fmt.Sprintf("Updating SunBook to %s…", rel.Tag))

	go func() {
		defer cancel()
		res, err := u.Apply(ctx, rel, cur, func(p updater.Progress) {
			a.post(func() {
				if gen != a.updater.generation || !a.updater.applying {
					return
				}
				a.updater.progress = p
				if a.modal != nil && a.modal.appUpdate() != nil {
					a.modal.Subtitle = a.appUpdateSubtitle()
				}
			})
		})
		var daemons []DaemonInfo
		if err == nil {
			daemons, _ = a.listBackgroundDaemons()
		}
		a.post(func() {
			if gen != a.updater.generation {
				return
			}
			a.updater.applying = false
			a.updater.cancel = nil
			ownModal := a.modal != nil && a.modal.appUpdate() != nil
			if err != nil {
				if errors.Is(err, context.Canceled) {
					a.updater.errMsg = "Update cancelled"
					a.notify("SunBook update cancelled")
				} else {
					a.updater.errMsg = err.Error()
					if errors.Is(err, updater.ErrTargetChanged) {
						a.updater.releaseFresh = false
					}
					a.notify("SunBook update failed: " + err.Error())
				}
				if ownModal {
					a.showAppUpdateModal()
				}
				return
			}
			resCopy := res
			a.updater.applied = &resCopy
			a.updater.daemons = daemons
			a.updater.errMsg = ""
			if ownModal {
				a.showAppUpdateModal()
			}
			a.notify(fmt.Sprintf("Updated SunBook v%s → v%s via %s · restart to use new version", res.FromVersion, res.ToVersion, res.Route.Label()))
		})
	}()
}

func (a *App) cancelAppUpdate() {
	if !a.updater.applying || a.updater.cancel == nil {
		return
	}
	if a.updater.progress.Stage == updater.StageReplacing {
		a.notify("Finalizing binary swap; please wait…")
		return
	}
	a.updater.cancel()
}

func (a *App) refreshAppUpdateDaemonsAsync() {
	if (a.daemon == nil || a.daemon.ListDaemons == nil) && a.daemonListFn == nil {
		return
	}
	go func() {
		list, err := a.listBackgroundDaemons()
		if err != nil {
			return
		}
		a.post(func() {
			a.updater.daemons = list
			if a.modal != nil && a.modal.appUpdate() != nil {
				a.showAppUpdateModal()
			}
		})
	}()
}

func (a *App) stopOtherIdleDaemonsForUpdate() {
	idleOlder := a.otherIdleOlderDaemons()
	if len(idleOlder) == 0 {
		a.notify("No idle older background daemons to stop")
		return
	}
	a.notify(fmt.Sprintf("Stopping %d idle older background daemon(s)…", len(idleOlder)))
	go func() {
		stopped := 0
		skipped := 0
		failed := 0
		for _, info := range idleOlder {
			err := a.stopIdleBackgroundDaemon(info.ID)
			if err == nil {
				stopped++
				continue
			}
			var ue *DaemonUnsavedError
			var fe *DaemonForceRequiredError
			var be *DaemonBusyError
			if errors.As(err, &ue) || errors.As(err, &fe) || errors.As(err, &be) {
				skipped++
			} else {
				failed++
			}
		}
		remaining, _ := a.listBackgroundDaemons()
		a.post(func() {
			a.updater.daemons = remaining
			if a.modal != nil && a.modal.appUpdate() != nil {
				a.showAppUpdateModal()
			}
			switch {
			case skipped > 0 && stopped > 0:
				a.notify(fmt.Sprintf("Stopped %d idle older daemon(s); kept %d active or unsaved daemon(s)", stopped, skipped))
			case skipped > 0:
				a.notify(fmt.Sprintf("Kept %d active or unsaved daemon(s) (save drafts or manage daemons)", skipped))
			case failed > 0:
				a.notify(fmt.Sprintf("Stopped %d idle daemon(s); %d failed to stop", stopped, failed))
			default:
				a.notify(fmt.Sprintf("Stopped %d idle older background daemon(s)", stopped))
			}
		})
	}()
}

func formatProgressBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func (a *App) appUpdateProgressLabel() string {
	p := a.updater.progress
	route := ""
	if p.Route != "" {
		route = " · " + p.Route.Label()
	}
	switch p.Stage {
	case updater.StageDownloading:
		if p.Total > 0 {
			pct := min(100, int((p.Downloaded*100)/p.Total))
			return fmt.Sprintf("◌ Downloading (%s / %s, %d%%)%s…", formatProgressBytes(p.Downloaded), formatProgressBytes(p.Total), pct, route)
		}
		if p.Downloaded > 0 {
			return fmt.Sprintf("◌ Downloading (%s)%s…", formatProgressBytes(p.Downloaded), route)
		}
		return "◌ Downloading release archive" + route + "…"
	case updater.StageVerifying:
		return "◌ Verifying SHA-256 and archive…"
	case updater.StageValidating:
		return "◌ Validating downloaded binary (--version)…"
	case updater.StageReplacing:
		return "◌ Replacing executable atomically…"
	default:
		return "◌ Updating SunBook…"
	}
}

func (a *App) appUpdateSubtitle() string {
	cur := currentBuildInfo.Version
	if cur == "" {
		cur = "dev"
	}
	if a.updater.applied != nil {
		return fmt.Sprintf("Updated v%s → v%s · restart to apply", a.updater.applied.FromVersion, a.updater.applied.ToVersion)
	}
	if a.updater.applying {
		return a.appUpdateProgressLabel()
	}
	if a.updater.loading {
		if a.cfg.EffectiveUpdateUseGHProxy() {
			return "Checking GitHub Releases (archive via gh-proxy)…"
		}
		return "Checking GitHub Releases (auto gh-proxy fallback)…"
	}
	if a.updater.errMsg != "" {
		return "Check/update failed · toggle gh-proxy (Ctrl+G) or refresh (Ctrl+R)"
	}
	if a.updater.releaseFresh && a.updater.release != nil {
		rel := a.updater.release
		if !rel.ChecksumTrusted {
			return fmt.Sprintf("v%s · %s detected · checksum unverified", cur, rel.Tag)
		}
		return fmt.Sprintf("v%s · Latest %s · %s", cur, rel.Tag, rel.Route.Label())
	}
	return "Current v" + cur + " · GitHub Releases"
}

func (a *App) appUpdateProxyItem() item {
	enabled := a.cfg.EffectiveUpdateUseGHProxy()
	check := "[ ]"
	detail := "auto"
	if enabled {
		check = "[x]"
		detail = "on"
	}
	return item{
		Label:     check + " Use gh-proxy for downloads",
		Detail:    detail,
		Search:    "gh-proxy proxy mirror fallback",
		Badge:     "⇄",
		BadgeKind: "muted",
		Action:    a.toggleAppUpdateProxy,
	}
}

func (a *App) showAppUpdateModal() {
	prevDetailTop := 0
	prevSelected := 0
	if u := a.modal.appUpdate(); u != nil {
		prevDetailTop = u.DetailTop
		prevSelected = a.modal.Selected
	}

	cur := currentBuildInfo.Version
	if cur == "" {
		cur = "dev"
	}
	rel := a.updater.release

	var items []item
	var body []string

	switch {
	case a.updater.applied != nil:
		res := a.updater.applied
		older := a.otherOlderDaemons()
		idleOlder := a.otherIdleOlderDaemons()
		quitLabel := "Quit completely now"
		quitDetail := "apply v" + res.ToVersion
		if a.daemon == nil {
			quitLabel = "Quit SunBook now"
		}
		items = append(items, item{
			Label:     quitLabel,
			Detail:    quitDetail,
			Badge:     "✓",
			BadgeKind: "ready",
			Action:    a.confirmQuitDocuments,
		})
		if len(idleOlder) > 0 {
			items = append(items, item{
				Label:     fmt.Sprintf("Stop idle daemons (%d)", len(idleOlder)),
				Detail:    "safe",
				Badge:     "■",
				BadgeKind: "warn",
				Action:    a.stopOtherIdleDaemonsForUpdate,
			})
		}
		if len(older) > 0 && a.daemon != nil {
			items = append(items, item{
				Label:     "Manage Daemons…",
				Detail:    "inspect",
				Badge:     "◇",
				BadgeKind: "accent",
				Action:    a.manageBackgroundDaemons,
			})
		}
		items = append(items, item{
			Label:     "Restart later",
			Detail:    "keep editing",
			Badge:     "→",
			BadgeKind: "muted",
		})
		body = []string{
			fmt.Sprintf("Updated SunBook: v%s → v%s (%s)", res.FromVersion, res.ToVersion, res.Route.Label()),
			"Binary: " + res.TargetPath,
			"Restart SunBook to launch v" + res.ToVersion + ".",
		}
		if len(older) > 0 {
			body = append(body, fmt.Sprintf("%d older background daemon(s) running (%d idle).", len(older), len(idleOlder)))
		}

	case a.updater.applying:
		items = append(items, item{
			Label:     "Cancel download",
			Detail:    "abort before swap",
			Badge:     "✕",
			BadgeKind: "danger",
			Action:    a.cancelAppUpdate,
		})
		body = []string{
			a.appUpdateProgressLabel(),
			"Verifies SHA-256 and --version before replacing the binary.",
		}

	default:
		if a.canInstallCurrentRelease() && rel != nil {
			hasUpdate := rel.HasUpdateFrom(cur)
			isDev := currentBuildInfo.ReleaseVersion == ""
			if hasUpdate {
				items = append(items, item{
					Label:     "Update to " + rel.Tag,
					Detail:    "GitHub",
					Badge:     "↑",
					BadgeKind: "update",
					Action:    func() { a.applyAppUpdate(false) },
				})
			} else if isDev && updater.CompareSemver(rel.Version, cur) == 0 {
				items = append(items, item{
					Label:     "Install official " + rel.Tag,
					Detail:    "release",
					Badge:     "↓",
					BadgeKind: "available",
					Action:    func() { a.applyAppUpdate(true) },
				})
			}
		}
		if rel != nil && rel.Notes != "" {
			notes := rel.Notes
			tag := rel.Tag
			items = append(items, item{
				Label:     "View release notes",
				Detail:    tag,
				Badge:     "≡",
				BadgeKind: "muted",
				Action:    func() { a.showAppReleaseNotes(tag, notes) },
			})
		}
		items = append(items,
			a.appUpdateProxyItem(),
			item{
				Label:     "Check GitHub Releases again",
				Detail:    "refresh",
				Badge:     "↻",
				BadgeKind: "muted",
				Action:    a.checkForAppUpdates,
			},
		)

		// Concise narrow-screen body (wide screens render the full right-hand card).
		if a.updater.errMsg != "" {
			body = append(body, "Error: "+a.updater.errMsg)
		} else if a.updater.loading {
			body = append(body, "Fetching latest GitHub Release (SHA256SUMS)…")
		} else if rel != nil && a.updater.releaseFresh {
			body = append(body,
				fmt.Sprintf("Current: v%s · Latest: %s · Route: %s", cur, rel.Tag, rel.Route.Label()),
			)
			if !rel.ChecksumTrusted {
				body = append(body, "Blocked: checksum unverified (requires direct GitHub SHA256SUMS or release signature).")
			}
			if a.updater.preflightErr != nil {
				body = append(body, "Preflight: "+a.updater.preflightErr.Error())
			}
		}
	}

	hint := "↑/↓ choose · Enter runs · Ctrl+D update · Ctrl+G proxy · Ctrl+R refresh · Ctrl+↑/↓ scroll · Esc close"
	if a.updater.applied != nil {
		hint = "↑/↓ choose · Enter runs · Ctrl+↑/↓ scroll · Esc close"
	}

	m := &modal{
		Title:    "SunBook Update",
		Subtitle: a.appUpdateSubtitle(),
		Items:    items,
		Body:     body,
		Hint:     hint,
		Content:  newAppUpdateModal(prevDetailTop),
	}
	a.setModal(m)
	if prevSelected >= 0 && prevSelected < len(m.Visible) {
		m.Selected = prevSelected
	}
}

func (a *App) showAppReleaseNotes(tag, notes string) {
	lines := strings.Split(strings.ReplaceAll(notes, "\r\n", "\n"), "\n")
	a.setModal(&modal{
		Title:    "Release Notes · " + tag,
		Subtitle: "github.com/Sunmedalia/SunBook",
		Body:     lines,
		Hint:     "↑/↓ scroll · ←/→ pan · Esc back",
		Cancel:   a.showAppUpdateModal,
	})
}

func (a *App) triggerAppUpdatePrimaryAction() {
	if a.updater.applied != nil {
		a.confirmQuitDocuments()
		return
	}
	if a.updater.applying || a.updater.loading {
		return
	}
	if a.updater.errMsg != "" || !a.updater.releaseFresh || a.updater.release == nil {
		a.notify("Refresh GitHub Releases successfully before installing an update")
		return
	}
	if !a.updater.release.ChecksumTrusted {
		msg := a.updater.release.UntrustedReason
		if msg == "" {
			msg = "Release checksum could not be verified; refusing to install"
		}
		a.notify(msg)
		return
	}
	cur := currentBuildInfo.Version
	if a.updater.release.HasUpdateFrom(cur) {
		a.applyAppUpdate(false)
		return
	}
	if currentBuildInfo.ReleaseVersion == "" && updater.CompareSemver(a.updater.release.Version, cur) == 0 {
		a.applyAppUpdate(true)
		return
	}
	a.notify("SunBook is already up to date (" + a.updater.release.Tag + ")")
}

func (a *App) appUpdateKey(m *modal, _ *tcell.EventKey, name string) bool {
	u := m.appUpdate()
	if u == nil {
		return false
	}
	switch name {
	case "ctrl+d":
		a.triggerAppUpdatePrimaryAction()
		return true
	case "ctrl+g":
		a.toggleAppUpdateProxy()
		return true
	case "ctrl+r":
		if !a.updater.applying && a.updater.applied == nil {
			a.checkForAppUpdates()
		}
		return true
	case "ctrl+up":
		if u.DetailRect.H > 0 {
			u.DetailTop = max(0, u.DetailTop-1)
			return true
		}
	case "ctrl+down":
		if u.DetailRect.H > 0 {
			maxTop := max(0, u.DetailLines-max(1, u.DetailRect.H-5))
			u.DetailTop = min(maxTop, u.DetailTop+1)
			return true
		}
	}
	return false
}

func (a *App) appUpdateMouse(m *modal, x, y int, fresh bool, wheel int) bool {
	u := m.appUpdate()
	if u == nil {
		return false
	}
	if wheel != 0 && u.DetailRect.contains(x, y) {
		bodyH := max(1, u.DetailRect.H-5)
		maxTop := max(0, u.DetailLines-bodyH)
		u.DetailTop = max(0, min(maxTop, u.DetailTop+wheel))
		return true
	}
	if !fresh {
		return false
	}
	for _, act := range u.Actions {
		if act.Rect.contains(x, y) {
			if act.Disabled {
				return true
			}
			switch act.ID {
			case "update":
				a.triggerAppUpdatePrimaryAction()
			case "proxy":
				a.toggleAppUpdateProxy()
			case "refresh":
				a.checkForAppUpdates()
			case "cancel":
				a.cancelAppUpdate()
			case "quit":
				a.confirmQuitDocuments()
			case "stop-daemons":
				a.stopOtherIdleDaemonsForUpdate()
			case "close":
				a.dismissModal()
			}
			return true
		}
	}
	return false
}

func (a *App) drawAppUpdatePreview(m *modal, r rect) {
	u := m.appUpdate()
	if u == nil || r.W <= 4 || r.H <= 2 {
		return
	}
	u.Actions = nil
	u.DetailLines = 0
	a.fill(r, a.base)

	type detailLine struct {
		key   string
		value string
		meta  bool
		style tcell.Style
	}
	var lines []detailLine

	cur := currentBuildInfo.Version
	if cur == "" {
		cur = "dev"
	}
	curMeta := "v" + cur
	if currentBuildInfo.ReleaseVersion != "" {
		curMeta += " (release)"
	} else if currentBuildInfo.RawBuildID != "" {
		curMeta += " (" + currentBuildInfo.RawBuildID + ")"
	}
	goos, goarch := a.appUpdatePlatform()
	rel := a.updater.release
	fresh := a.updater.releaseFresh && rel != nil

	// Top showcase header band.
	headerStyle := a.chrome.Background(a.colors.inset)
	a.fill(rect{r.X, r.Y, r.W, 1}, headerStyle)
	verPill := " v" + cur + " "
	if a.updater.applied != nil {
		verPill = " v" + a.updater.applied.ToVersion + " "
	} else if rel != nil {
		verPill = " " + rel.Tag + " "
	}
	verW := text.Width(verPill, 4)
	titleMax := max(0, r.W-3-verW)
	icon := a.actionIcon("app.checkUpdate", "Update")
	if icon == "" {
		icon = "↑"
	}
	headerTitle := iconWithLabel(icon, "SunBook Online Update")
	a.put(r.X+1, r.Y, titleMax, fitLabel(headerTitle, titleMax), headerStyle.Foreground(a.accent.GetForeground()).Bold(true))
	if verW < r.W-4 {
		a.put(r.X+r.W-1-verW, r.Y, verW, verPill, headerStyle.Background(a.colors.raised).Foreground(a.base.GetForeground()).Bold(true))
	}

	// Status banner on r.Y+1.
	statusText := "◌ Ready to check GitHub Releases"
	statusStyle := a.base.Foreground(a.colors.info)
	switch {
	case a.updater.applied != nil:
		statusText = fmt.Sprintf("✓ Updated to v%s on disk · Restart required", a.updater.applied.ToVersion)
		statusStyle = a.base.Foreground(a.colors.success).Bold(true)
	case a.updater.applying:
		statusText = a.appUpdateProgressLabel()
		statusStyle = a.accent.Bold(true)
	case a.updater.loading:
		statusText = "◌ Syncing latest GitHub Release (SHA256SUMS)…"
		statusStyle = a.accent.Bold(true)
	case a.updater.errMsg != "":
		statusText = "✕ Update check or download failed"
		statusStyle = a.base.Foreground(a.colors.danger).Bold(true)
	case fresh:
		_, supported := rel.AssetFor(goos, goarch)
		cmp := updater.CompareSemver(rel.Version, cur)
		switch {
		case !rel.ChecksumTrusted:
			statusText = fmt.Sprintf("✕ %s detected · checksum unverified (install blocked)", rel.Tag)
			statusStyle = a.base.Foreground(a.colors.danger).Bold(true)
		case cmp > 0 && !supported:
			statusText = fmt.Sprintf("✕ %s unavailable for %s/%s", rel.Tag, goos, goarch)
			statusStyle = a.base.Foreground(a.colors.danger).Bold(true)
		case cmp > 0:
			statusText = fmt.Sprintf("↑ Update available · v%s → %s", cur, rel.Tag)
			statusStyle = a.base.Foreground(a.colors.warning).Bold(true)
		case cmp == 0:
			statusText = fmt.Sprintf("● Up to date · %s", rel.Tag)
			statusStyle = a.base.Foreground(a.colors.success).Bold(true)
		default:
			statusText = fmt.Sprintf("● Current v%s is newer than latest %s", cur, rel.Tag)
			statusStyle = a.base.Foreground(a.colors.info).Bold(true)
		}
	}
	if r.H > 2 {
		a.put(r.X+1, r.Y+1, r.W-2, fitLabel(statusText, r.W-2), statusStyle)
	}
	if r.H > 3 {
		a.put(r.X+1, r.Y+2, r.W-2, strings.Repeat("─", max(0, r.W-2)), a.base.Foreground(a.colors.border))
	}

	descW := max(1, r.W-3)
	metaW := max(1, r.W-14)
	addMeta := func(key, val string, st tcell.Style) {
		if val == "" {
			return
		}
		for i, wline := range wrapText(val, metaW) {
			k := ""
			if i == 0 {
				k = key
			}
			lines = append(lines, detailLine{key: k, value: wline, meta: true, style: st})
		}
	}

	if a.updater.errMsg != "" {
		for _, dl := range wrapText(a.updater.errMsg, descW) {
			lines = append(lines, detailLine{value: dl, style: a.base.Foreground(a.colors.danger)})
		}
		lines = append(lines, detailLine{style: a.base})
		for _, dl := range wrapText("Tip: Toggle gh-proxy (Ctrl+G) or retry with Refresh (Ctrl+R).", descW) {
			lines = append(lines, detailLine{value: dl, style: a.muted})
		}
		lines = append(lines, detailLine{style: a.base})
	} else if a.updater.applied != nil {
		for _, dl := range wrapText("The new SunBook binary has been verified and atomically installed. Quit and re-run sunbook to launch the updated version.", descW) {
			lines = append(lines, detailLine{value: dl, style: a.base})
		}
		lines = append(lines, detailLine{style: a.base})
	} else if fresh && !rel.ChecksumTrusted {
		reason := rel.UntrustedReason
		if reason == "" {
			reason = "SHA256SUMS could not be verified directly from GitHub or with a SunBook release signature."
		}
		for _, dl := range wrapText(reason, descW) {
			lines = append(lines, detailLine{value: dl, style: a.base.Foreground(a.colors.danger)})
		}
		lines = append(lines, detailLine{style: a.base})
	}

	addMeta("Current", curMeta, a.base)
	if a.updater.applied != nil {
		addMeta("Installed", "v"+a.updater.applied.ToVersion, a.base.Foreground(a.colors.success).Bold(true))
	} else if rel != nil {
		latestLabel := rel.Tag
		if !fresh {
			latestLabel += " (previous · view only)"
		}
		addMeta("Latest", latestLabel, a.base.Foreground(a.accent.GetForeground()).Bold(fresh))
	}

	platLabel := goos + "/" + goarch
	var matchedAsset *updater.PlatformAsset
	if rel != nil {
		if art, ok := rel.AssetFor(goos, goarch); ok {
			matchedAsset = &art
			platLabel += " · " + art.Filename
		} else {
			platLabel += " (not in release)"
		}
	}
	addMeta("Platform", platLabel, a.base)

	routeLabel := "Direct HTTPS (auto gh-proxy fallback)"
	if a.cfg.EffectiveUpdateUseGHProxy() {
		routeLabel = "gh-proxy.com for archive downloads"
	}
	if a.updater.applied != nil {
		routeLabel = a.updater.applied.Route.Label()
	} else if rel != nil {
		routeLabel = rel.Route.Label()
		if rel.Route == updater.RouteGHProxyFallback && rel.DirectError != "" {
			routeLabel += " · direct failed"
		}
	}
	addMeta("Route", routeLabel, a.base.Foreground(a.accent.GetForeground()))

	if rel != nil {
		switch {
		case rel.SignatureVerified:
			addMeta("Trust", "Verified via Ed25519 signature", a.base.Foreground(a.colors.success))
		case rel.ChecksumTrusted:
			addMeta("Trust", "Verified via direct GitHub HTTPS", a.base.Foreground(a.colors.success))
		default:
			addMeta("Trust", "Unverified (installation blocked)", a.base.Foreground(a.colors.danger))
		}
	}

	if a.updater.applied != nil {
		addMeta("Binary", a.updater.applied.TargetPath, a.muted)
		addMeta("SHA-256", shortSHA256(a.updater.applied.SHA256), a.muted)
		if older := a.otherOlderDaemons(); len(older) > 0 {
			idleCount := len(a.otherIdleOlderDaemons())
			activeCount := len(older) - idleCount
			dSummary := fmt.Sprintf("%d older running (%d idle", len(older), idleCount)
			if activeCount > 0 {
				dSummary += fmt.Sprintf(", %d active/unsaved", activeCount)
			}
			dSummary += ")"
			addMeta("Daemons", dSummary, a.base.Foreground(a.colors.warning))
		}
	} else {
		if a.updater.execDisplay != "" {
			addMeta("Binary", a.updater.execDisplay, a.muted)
		}
		if a.updater.preflightErr != nil {
			addMeta("Warning", a.updater.preflightErr.Error(), a.base.Foreground(a.colors.warning))
		}
		if matchedAsset != nil {
			addMeta("SHA-256", shortSHA256(matchedAsset.SHA256), a.muted)
		}
	}
	repo := updater.DefaultRepoURL
	if rel != nil && rel.RepoURL != "" {
		repo = rel.RepoURL
	}
	addMeta("Source", shortRepoLabel(repo), a.base.Foreground(a.colors.info))
	addMeta("Security", "Requires trusted SHA-256 (direct GitHub or Ed25519 signature), single-binary tar, executable check, and locked atomic replace.", a.muted)

	if rel != nil && rel.Notes != "" {
		lines = append(lines, detailLine{style: a.base})
		lines = append(lines, detailLine{value: "Release Notes (" + rel.Tag + ")", style: a.accent.Bold(true)})
		for _, rawLine := range strings.Split(rel.Notes, "\n") {
			trimmed := strings.TrimRight(rawLine, " \t")
			if trimmed == "" {
				lines = append(lines, detailLine{style: a.base})
				continue
			}
			st := a.base
			if strings.HasPrefix(trimmed, "#") {
				st = a.base.Foreground(a.colors.info).Bold(true)
			}
			for _, wl := range wrapText(trimmed, descW) {
				lines = append(lines, detailLine{value: wl, style: st})
			}
		}
	}

	// Render scrollable detail body between r.Y+3 and actionRow-1.
	bodyY := r.Y + 3
	actionRow := r.Y + r.H - 1
	bodyH := max(0, actionRow-bodyY-1)
	u.DetailLines = len(lines)
	if bodyH > 0 {
		u.DetailTop = max(0, min(u.DetailTop, max(0, len(lines)-bodyH)))
		textW := r.W - 2
		needScroll := len(lines) > bodyH
		if needScroll {
			textW = max(1, r.W-3)
		}
		for i := 0; i < bodyH && i+u.DetailTop < len(lines); i++ {
			dl := lines[i+u.DetailTop]
			y := bodyY + i
			if dl.key != "" {
				a.put(r.X+1, y, min(9, textW), fitLabel(dl.key, 9), a.muted.Bold(true))
				if textW > 10 {
					a.put(r.X+11, y, textW-10, fitLabel(dl.value, textW-10), dl.style)
				}
			} else if dl.value != "" {
				col := r.X + 1
				w := textW
				if dl.meta {
					col = r.X + 11
					w = max(0, textW-10)
				}
				a.put(col, y, w, fitLabel(dl.value, w), dl.style)
			}
		}
		if needScroll {
			a.drawScrollTrack(rect{r.X, bodyY, r.W, bodyH}, u.DetailTop, bodyH, len(lines), a.base)
		}
	}

	// Bottom interactive action bar inside the right pane.
	if actionRow > bodyY {
		a.put(r.X+1, actionRow-1, r.W-2, strings.Repeat("─", max(0, r.W-2)), a.base.Foreground(a.colors.border))
		var buttons []appUpdateAction
		switch {
		case a.updater.applied != nil:
			buttons = append(buttons, appUpdateAction{ID: "quit", Label: "Quit Now", Primary: true})
			if len(a.otherIdleOlderDaemons()) > 0 {
				buttons = append(buttons, appUpdateAction{ID: "stop-daemons", Label: "Stop Idle Daemons"})
			}
			buttons = append(buttons, appUpdateAction{ID: "close", Label: "Later"})
		case a.updater.applying:
			buttons = append(buttons, appUpdateAction{
				ID:       "cancel",
				Label:    "Cancel",
				Disabled: a.updater.progress.Stage == updater.StageReplacing,
			})
		default:
			if fresh {
				_, supported := rel.AssetFor(goos, goarch)
				hasUpdate := rel.HasUpdateFrom(cur)
				canInstall := a.canInstallCurrentRelease()
				if hasUpdate {
					lbl := "Update"
					if !rel.ChecksumTrusted {
						lbl = "Unverified"
					} else if !supported {
						lbl = "Unavailable"
					}
					buttons = append(buttons, appUpdateAction{
						ID:       "update",
						Label:    lbl,
						Primary:  canInstall,
						Disabled: !canInstall,
					})
				} else if currentBuildInfo.ReleaseVersion == "" && updater.CompareSemver(rel.Version, cur) == 0 && canInstall {
					buttons = append(buttons, appUpdateAction{
						ID:    "update",
						Label: "Install Release",
					})
				}
			}
			proxyLbl := "Proxy: Auto"
			if a.cfg.EffectiveUpdateUseGHProxy() {
				proxyLbl = "Proxy: On"
			}
			buttons = append(buttons,
				appUpdateAction{ID: "proxy", Label: proxyLbl, Active: a.cfg.EffectiveUpdateUseGHProxy()},
				appUpdateAction{ID: "refresh", Label: "Refresh", Disabled: a.updater.loading},
			)
		}
		x := r.X + 1
		end := r.X + r.W - 1
		for _, btn := range buttons {
			bw := text.Width(btn.Label, 4) + 2
			if x+bw > end {
				break
			}
			btn.Rect = rect{x, actionRow, bw, 1}
			a.drawStoreActionButton(btn.Rect, btn.Label, btn.Primary, btn.Active, btn.Disabled)
			u.Actions = append(u.Actions, btn)
			x += bw + 1
		}
	}
}
