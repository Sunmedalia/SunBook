package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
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
	StopDaemon     func(info daemon.Info, force bool, timeout time.Duration) error
}

func listUIDaemons(cfgPath string) ([]ui.DaemonInfo, error) {
	list, err := daemon.List(cfgPath)
	if err != nil {
		return nil, err
	}
	out := make([]ui.DaemonInfo, 0, len(list))
	for _, item := range list {
		out = append(out, ui.DaemonInfo{
			ID:           item.ID,
			PID:          item.PID,
			Root:         item.Root,
			Version:      item.Version,
			Attached:     item.Attached,
			OpenDocs:     item.OpenDocs,
			DirtyDocs:    item.DirtyDocs,
			Terminals:    item.Terminals,
			StartedAt:    item.StartedAt,
			SafeShutdown: item.SafeShutdown,
		})
	}
	return out, nil
}

func killUIDaemon(cfgPath, targetID string, force bool) error {
	list, err := daemon.List(cfgPath)
	if err != nil {
		return err
	}
	for _, item := range list {
		if item.ID == targetID {
			stopErr := daemon.StopDaemon(item, force, 4*time.Second)
			if stopErr != nil {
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
			}
			return stopErr
		}
	}
	return fmt.Errorf("daemon %s is no longer running", targetID)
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
	if asset, ok := rel.AssetFor(goos, goarch); ok {
		fmt.Fprintf(out, "Platform: %s/%s (%s)\n", goos, goarch, asset.Filename)
		fmt.Fprintf(out, "SHA-256:  %s\n", asset.SHA256)
	} else {
		fmt.Fprintf(out, "Platform: %s/%s (no prebuilt release archive)\n", goos, goarch)
	}
	cmp := updater.CompareSemver(rel.Version, binfo.Version)
	switch {
	case cmp > 0:
		if _, ok := rel.AssetFor(goos, goarch); ok {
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
	fmt.Fprintf(out, "Latest release: %s via %s\n", rel.Tag, routeSummary(rel.Route, rel.DirectError))

	cmp := updater.CompareSemver(rel.Version, binfo.Version)
	if cmp <= 0 && !opts.ForceReinstall {
		if cmp == 0 {
			if binfo.ReleaseVersion == "" {
				fmt.Fprintf(out, "SunBook %s matches latest release %s (dev build). Re-run with --force to install the official release.\n", buildLabel(binfo), rel.Tag)
			} else {
				fmt.Fprintf(out, "SunBook is already up to date (%s).\n", rel.Tag)
			}
			return nil
		}
		fmt.Fprintf(out, "Current SunBook %s is newer than latest GitHub release %s. Re-run with --force to downgrade.\n", buildLabel(binfo), rel.Tag)
		return nil
	}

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

	listFn := opts.ListDaemons
	stopFn := opts.StopDaemon
	if listFn == nil && daemon.Supported() {
		listFn = daemon.List
	}
	if stopFn == nil && daemon.Supported() {
		stopFn = daemon.StopDaemon
	}
	if listFn == nil {
		return nil
	}
	daemons, listErr := listFn(cfgPath)
	if listErr != nil || len(daemons) == 0 {
		return nil
	}

	if opts.StopDaemons && stopFn != nil {
		stopped := 0
		skipped := 0
		for _, info := range daemons {
			if err := stopFn(info, false, 4*time.Second); err != nil {
				skipped++
				fmt.Fprintf(errOut, "sunbook: kept daemon %s (pid %d, %s): %v\n", info.ID, info.PID, info.Root, err)
				continue
			}
			stopped++
			fmt.Fprintf(out, "Stopped background daemon %s (pid %d) for %s\n", info.ID, info.PID, info.Root)
		}
		if skipped > 0 {
			fmt.Fprintf(out, "Stopped %d daemon(s); %d daemon(s) left running to protect unsaved edits.\n", stopped, skipped)
		}
		return nil
	}

	fmt.Fprintf(out, "Notice: %d background daemon(s) are still running an older process:\n", len(daemons))
	for _, info := range daemons {
		ver := ""
		if info.Version != "" {
			ver = "v" + info.Version + ", "
		}
		unsaved := ""
		if info.DirtyDocs > 0 {
			unsaved = fmt.Sprintf(", %d unsaved", info.DirtyDocs)
		}
		fmt.Fprintf(out, "  - %s (%spid %d, %d docs%s, %d terms) %s\n", info.ID, ver, info.PID, info.OpenDocs, unsaved, info.Terminals, info.Root)
	}
	fmt.Fprintln(out, "Run 'sunbook --kill-all-daemons' (or 'sunbook --update --stop-daemons' next time) to restart them on the new version.")
	return nil
}
