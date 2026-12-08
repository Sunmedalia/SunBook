package ui

import (
	"context"
	"net/http"
	"sync"
	"time"

	"sunbook/internal/plugin"
	"sunbook/internal/sysmetrics"
	"sunbook/internal/workspace"
)

type hostMetricsCacheKey struct {
	ws        workspace.Backend
	wsGen     uint64
	diskPaths string
}

type hostMetricsCacheEntry struct {
	snap      sysmetrics.Snapshot
	err       error
	fetchedAt time.Time
	seq       uint64
}

// hostMetricsStore encapsulates mutex-guarded host metrics cache state behind
// a pointer so pluginState remains copy-safe under go vet copylocks.
type hostMetricsStore struct {
	mu    sync.Mutex
	epoch uint64
	seq   uint64
	cache map[hostMetricsCacheKey]hostMetricsCacheEntry
}

// pluginState owns plugin runtime manager, sidebar list/filter, command hits,
// status bars, popover, split preview, store catalog, and host metrics cache.
type pluginState struct {
	hostMetrics              *hostMetricsStore
	plugins                  *plugin.Manager
	pluginStatuses           []plugin.Status
	pluginSelected           int
	pluginTop                int
	pluginSelectID           string
	pluginFilter             string
	pluginFilterCursor       int
	pluginFilterOffset       int
	pluginFilterRect         rect
	pluginListRect           rect
	pluginListSlots          int
	pluginCommandHits        []pluginCommandHit
	pluginCommandHover       string
	pluginStatusBars         map[pluginStatusBarKey]*pluginStatusBarState
	pluginStatusBarRects     map[string]rect
	pluginPopover            *pluginPopoverState
	pluginSettingsVersion    map[string]uint64
	lastPluginResult         *pluginOutcome
	markdownPreview          *pluginSplitPreview
	pluginStoreCancel        context.CancelFunc
	pluginStoreGeneration    uint64
	pluginStoreLoading       bool
	pluginStoreInstalling    bool
	pluginStoreInstallingID  string
	pluginStoreFilter        string
	pluginStoreError         string
	pluginStoreHTTP          *http.Client
	pluginCatalog            []plugin.StorePlugin
	pluginRefreshing         bool
	pluginRefreshPending     bool
	pluginReviewAfterRefresh string
	nextPluginScan           time.Time
}

func newPluginState(ctx context.Context, pluginDir string) pluginState {
	return pluginState{
		hostMetrics:           &hostMetricsStore{},
		plugins:               plugin.NewManager(ctx, pluginDir),
		pluginStatusBars:      map[pluginStatusBarKey]*pluginStatusBarState{},
		pluginStatusBarRects:  map[string]rect{},
		pluginSettingsVersion: map[string]uint64{},
	}
}

func (a *App) closePlugins() {
	if a.pluginStoreCancel != nil {
		a.pluginStoreCancel()
		a.pluginStoreCancel = nil
	}
	if a.plugins != nil {
		a.plugins.Close()
	}
}

func (a *App) resetPluginsForWorkspaceSwitch() {
	a.bumpWorkspaceGeneration()
	a.lastPluginResult = nil
	a.markdownPreview = nil
}
