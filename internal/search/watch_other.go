//go:build !windows

package search

func startPlatformDirWatcher(_ string, _ *WorkspaceCache) dirWatcher {
	return nil
}
