package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/daemon"
	"sunbook/internal/ui"
	"sunbook/internal/updater"
)

type cliUpdateOptions struct {
	ForceGHProxy   bool
	ForceReinstall bool
	StopDaemons    bool
	Updater        *updater.Updater
	ListDaemons    func(cfgPath string) ([]daemon.Info, error)
	StopIdleDaemon func(info daemon.Info, timeout time.Duration) error
}

func listUIDaemons(cfgPath string) ([]ui.DaemonInfo, error) {
	list, err := daemon.List(cfgPath)
	if err != nil {
		return nil, err
	}
	out := make([]ui.DaemonInfo, 0, len(list))
	for _, item := range list {
		out = append(out, ui.DaemonInfo{
			ID:                 item.ID,
			PID:                item.PID,
			Root:               item.Root,
			Version:            item.Version,
			Attached:           item.Attached,
			OpenDocs:           item.OpenDocs,
			DirtyDocs:          item.DirtyDocs,
			Terminals:          item.Terminals,
			ForwardedPorts:     item.ForwardedPorts,
			ActiveAgents:       item.ActiveAgents,
			PendingPermissions: item.PendingPermissions,
			PendingReviews:     item.PendingReviews,
			WorkspaceMode:      item.WorkspaceMode,
			ActiveLanes:        item.ActiveLanes,
			RunningLanes:       item.RunningLanes,
			StartedAt:          item.StartedAt,
			SafeShutdown:       item.SafeShutdown,
			IdleShutdown:       item.IdleShutdown,
		})
	}
	return out, nil
}

func mapDaemonStopError(item daemon.Info, stopErr error) error {
	if stopErr == nil {
		return nil
	}
	var ue *daemon.UnsavedChangesError
	if errors.As(stopErr, &ue) {
		return &ui.DaemonUnsavedError{
			Root:      ue.Root,
			DirtyDocs: ue.DirtyDocs,
		}
	}
	if errors.Is(stopErr, daemon.ErrShutdownRefused) {
		return &ui.DaemonForceRequiredError{
			Root:    item.Root,
			Message: stopErr.Error(),
		}
	}
	return stopErr
}

func killUIDaemon(cfgPath, targetID string, force bool) error {
	list, err := daemon.List(cfgPath)
	if err != nil {
		return err
	}
	for _, item := range list {
		if item.ID == targetID {
			return mapDaemonStopError(item, daemon.StopDaemon(item, force, 4*time.Second))
		}
	}
	return fmt.Errorf("daemon %s is no longer running", targetID)
}

func stopIdleUIDaemon(cfgPath, targetID string) error {
	list, err := daemon.List(cfgPath)
	if err != nil {
		return err
	}
	for _, item := range list {
		if item.ID == targetID {
			return mapDaemonStopError(item, daemon.StopIdleDaemon(item, 4*time.Second))
		}
	}
	return fmt.Errorf("daemon %s is no longer running", targetID)
}

func isOlderDaemonVersion(daemonVer, targetVer string) bool {
	dv := strings.TrimSpace(daemonVer)
	if dv == "" {
		return true
	}
	if strings.TrimSpace(targetVer) == "" {
		return true
	}
	return updater.CompareSemver(dv, targetVer) < 0
}

func daemonBusyReason(info daemon.Info) string {
	var parts []string
	if info.Attached {
		parts = append(parts, "client attached")
	}
	if info.DirtyDocs > 0 {
		parts = append(parts, fmt.Sprintf("%d unsaved file(s)", info.DirtyDocs))
	}
	if info.Terminals > 0 {
		parts = append(parts, fmt.Sprintf("%d running terminal(s)", info.Terminals))
	}
	if info.ForwardedPorts > 0 {
		parts = append(parts, fmt.Sprintf("%d forwarded port(s)", info.ForwardedPorts))
	}
	if info.ActiveAgents > 0 {
		parts = append(parts, fmt.Sprintf("%d active ACP agent(s)", info.ActiveAgents))
	}
	if info.PendingPermissions > 0 {
		parts = append(parts, fmt.Sprintf("%d pending permission(s)", info.PendingPermissions))
	}
	if info.RunningLanes > 0 {
		parts = append(parts, fmt.Sprintf("%d running agent lane(s)", info.RunningLanes))
	}
	return strings.Join(parts, ", ")
}

func buildLabel(binfo ui.BuildInfo) string {
	if binfo.ReleaseVersion != "" {
		return "v" + binfo.Version
	}
	if binfo.RawBuildID != "" {
		return fmt.Sprintf("v%s (%s)", binfo.Version, binfo.RawBuildID)
	}
	return "v" + binfo.Version
}

func routeSummary(route updater.Route, directErr string) string {
	if route == updater.RouteGHProxyFallback && directErr != "" {
		return fmt.Sprintf("%s (direct error: %s)", route.Label(), directErr)
	}
	return route.Label()
}

func trustSummary(rel updater.Release) string {
	switch {
	case rel.SignatureVerified:
		return "Verified via SunBook Ed25519 signature"
	case rel.ChecksumTrusted:
		return "Verified via direct GitHub HTTPS"
	case rel.UntrustedReason != "":
		return "UNVERIFIED (" + rel.UntrustedReason + ")"
	default:
		return "UNVERIFIED (installation blocked)"
	}
}

func newCLIUpdater(cfg config.Config, forceGHProxy bool, override *updater.Updater) updater.Updater {
	if override != nil {
		u := *override
		if forceGHProxy {
			u.UseGHProxy = true
		}
		return u
	}
	return updater.New(forceGHProxy || cfg.EffectiveUpdateUseGHProxy())
}

func runCheckUpdate(ctx context.Context, out io.Writer, cfg config.Config, binfo ui.BuildInfo, forceGHProxy bool, override *updater.Updater) error {
	u := newCLIUpdater(cfg, forceGHProxy, override)
	rel, err := u.CheckLatest(ctx)
	if err != nil {
		return err
	}
	goos, goarch := u.GOOS, u.GOARCH
	if goos == "" {
		goos = runtime.GOOS
	}
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	fmt.Fprintf(out, "Current:  SunBook %s\n", buildLabel(binfo))
	fmt.Fprintf(out, "Latest:   SunBook %s (%s)\n", rel.Tag, rel.ReleaseURL)
	fmt.Fprintf(out, "Route:    %s\n", routeSummary(rel.Route, rel.DirectError))
	fmt.Fprintf(out, "Trust:    %s\n", trustSummary(rel))
	if asset, ok := rel.AssetFor(goos, goarch); ok {
		fmt.Fprintf(out, "Platform: %s/%s (%s)\n", goos, goarch, asset.Filename)
		fmt.Fprintf(out, "SHA-256:  %s\n", asset.SHA256)
	} else {
		fmt.Fprintf(out, "Platform: %s/%s (no prebuilt release archive)\n", goos, goarch)
	}
	cmp := updater.CompareSemver(rel.Version, binfo.Version)
	switch {
	case cmp > 0:
		if !rel.ChecksumTrusted {
			fmt.Fprintf(out, "Status:   Update %s detected, but checksum is unverified; installation is blocked until direct GitHub SHA256SUMS or a signed manifest is available.\n", rel.Tag)
		} else if _, ok := rel.AssetFor(goos, goarch); ok {
			fmt.Fprintf(out, "Status:   Update available (v%s -> %s). Run 'sunbook --update' to install.\n", binfo.Version, rel.Tag)
		} else {
			fmt.Fprintf(out, "Status:   Update %s is available, but has no prebuilt binary for %s/%s.\n", rel.Tag, goos, goarch)
		}
	case cmp == 0:
		if binfo.ReleaseVersion == "" {
			fmt.Fprintf(out, "Status:   Up to date with %s (running dev build; pass 'sunbook --update --force' to install official release).\n", rel.Tag)
		} else {
			fmt.Fprintf(out, "Status:   SunBook is up to date (%s).\n", rel.Tag)
		}
	default:
		fmt.Fprintf(out, "Status:   Current version (v%s) is newer than latest GitHub release (%s).\n", binfo.Version, rel.Tag)
	}
	return nil
}

func runSelfUpdate(ctx context.Context, out, errOut io.Writer, cfgPath string, cfg config.Config, binfo ui.BuildInfo, opts cliUpdateOptions) error {
	u := newCLIUpdater(cfg, opts.ForceGHProxy, opts.Updater)
	fmt.Fprintln(out, "Checking GitHub Releases for SunBook updates...")
	rel, err := u.CheckLatest(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Latest release: %s via %s (%s)\n", rel.Tag, routeSummary(rel.Route, rel.DirectError), trustSummary(rel))

	cmp := updater.CompareSemver(rel.Version, binfo.Version)
	if cmp <= 0 && !opts.ForceReinstall {
		if cmp == 0 {
			if binfo.ReleaseVersion == "" {
				fmt.Fprintf(out, "SunBook %s matches latest release %s (dev build). Re-run with --force to install the official release.\n", buildLabel(binfo), rel.Tag)
			} else {
				fmt.Fprintf(out, "SunBook is already up to date (%s).\n", rel.Tag)
			}
		} else {
			fmt.Fprintf(out, "Current SunBook %s is newer than latest GitHub release %s. Re-run with --force to downgrade.\n", buildLabel(binfo), rel.Tag)
		}
		if opts.StopDaemons {
			installedVer := binfo.Version
			if diskVer, derr := u.ReadInstalledVersion(ctx); derr == nil {
				if _, _, _, _, ok := updater.ParseSemver(diskVer); ok {
					installedVer = strings.TrimPrefix(strings.TrimSpace(diskVer), "v")
				}
			}
			return handlePostUpdateDaemons(out, errOut, cfgPath, installedVer, true, opts)
		}
		return nil
	}

	u.AllowSameVersion = opts.ForceReinstall
	u.AllowDowngrade = opts.ForceReinstall
	var lastStage updater.ProgressStage
	var lastRoute updater.Route
	res, err := u.Apply(ctx, rel, binfo.Version, func(p updater.Progress) {
		if p.Stage == lastStage && p.Route == lastRoute {
			return
		}
		lastStage = p.Stage
		lastRoute = p.Route
		switch p.Stage {
		case updater.StageDownloading:
			fmt.Fprintf(out, "Downloading %s via %s...\n", rel.Tag, p.Route.Label())
		case updater.StageVerifying:
			fmt.Fprintln(out, "Verifying SHA-256 checksum and archive...")
		case updater.StageValidating:
			fmt.Fprintln(out, "Validating downloaded binary...")
		case updater.StageReplacing:
			fmt.Fprintln(out, "Replacing executable atomically...")
		}
	})
	if err != nil {
		return err
	}

	fmt.Fprintf(out, "Updated SunBook v%s -> v%s (%s) via %s\n", res.FromVersion, res.ToVersion, res.TargetPath, routeSummary(res.Route, res.DirectError))
	return handlePostUpdateDaemons(out, errOut, cfgPath, res.ToVersion, opts.StopDaemons, opts)
}

func handlePostUpdateDaemons(out, errOut io.Writer, cfgPath, targetVersion string, stopDaemons bool, opts cliUpdateOptions) error {
	listFn := opts.ListDaemons
	stopIdleFn := opts.StopIdleDaemon
	if listFn == nil && daemon.Supported() {
		listFn = daemon.List
	}
	if stopIdleFn == nil && daemon.Supported() {
		stopIdleFn = daemon.StopIdleDaemon
	}
	if listFn == nil {
		return nil
	}
	daemons, listErr := listFn(cfgPath)
	if listErr != nil {
		fmt.Fprintf(errOut, "sunbook: failed to list background daemons: %v\n", listErr)
		return fmt.Errorf("list background daemons: %w", listErr)
	}

	var older []daemon.Info
	for _, info := range daemons {
		if isOlderDaemonVersion(info.Version, targetVersion) {
			older = append(older, info)
		}
	}
	if len(older) == 0 {
		if stopDaemons {
			fmt.Fprintln(out, "No older background daemons running.")
		}
		return nil
	}

	if stopDaemons && stopIdleFn != nil {
		stopped := 0
		skipped := 0
		for _, info := range older {
			if !info.IdleShutdown {
				skipped++
				fmt.Fprintf(errOut, "sunbook: kept older daemon %s (pid %d, %s): daemon lacks atomic idle-shutdown checks; stop manually with 'sunbook --kill-daemon'\n", info.ID, info.PID, info.Root)
				continue
			}
			if reason := daemonBusyReason(info); reason != "" {
				skipped++
				fmt.Fprintf(errOut, "sunbook: kept active/unsaved daemon %s (pid %d, %s): %s\n", info.ID, info.PID, info.Root, reason)
				continue
			}
			if err := stopIdleFn(info, 4*time.Second); err != nil {
				skipped++
				fmt.Fprintf(errOut, "sunbook: kept daemon %s (pid %d, %s): %v\n", info.ID, info.PID, info.Root, err)
				continue
			}
			stopped++
			fmt.Fprintf(out, "Stopped idle older daemon %s (pid %d) for %s\n", info.ID, info.PID, info.Root)
		}
		if skipped > 0 {
			fmt.Fprintf(out, "Stopped %d idle older daemon(s); kept %d active, legacy, or unsaved daemon(s).\n", stopped, skipped)
		}
		return nil
	}

	fmt.Fprintf(out, "Notice: %d older background daemon(s) are still running:\n", len(older))
	for _, info := range older {
		ver := ""
		if info.Version != "" {
			ver = "v" + info.Version + ", "
		}
		state := "idle"
		if !info.IdleShutdown {
			state = "legacy (manual stop required)"
		}
		if reason := daemonBusyReason(info); reason != "" {
			state = reason
		}
		fmt.Fprintf(out, "  - %s (%spid %d, %d docs, %s) %s\n", info.ID, ver, info.PID, info.OpenDocs, state, info.Root)
	}
	fmt.Fprintln(out, "Run 'sunbook --update --stop-daemons' to stop idle older daemons, or 'sunbook --kill-all-daemons' to stop all daemons.")
	return nil
}
