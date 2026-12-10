//go:build !windows

package agent

func systemCodePages() (consoleCP, oemCP, acp uint32) {
	return 65001, 65001, 65001
}
