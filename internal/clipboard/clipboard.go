package clipboard

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

const MaxOSC52Bytes = 100 * 1024

type Clipboard struct {
	mu   sync.Mutex
	Text string
}

// CanOSC52 reports whether s fits within a conservative terminal OSC 52 limit.
func CanOSC52(s string) bool { return len(s) > 0 && len(s) <= MaxOSC52Bytes }

// PreferOSC52 reports whether terminal OSC 52 should be emitted alongside or
// instead of local desktop clipboard utilities (e.g. inside an SSH session or
// when no desktop clipboard helper is available).
func PreferOSC52() bool {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return true
	}
	_, write := commands()
	return len(write) == 0
}

// SetInternal records s in the process-local clipboard without invoking any
// external helper.
func (c *Clipboard) SetInternal(s string) {
	c.mu.Lock()
	c.Text = s
	c.mu.Unlock()
}

func commands() (read, write []string) {
	if runtime.GOOS == "darwin" {
		return []string{"pbpaste"}, []string{"pbcopy"}
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if _, e := exec.LookPath("wl-copy"); e == nil {
			return []string{"wl-paste", "--no-newline"}, []string{"wl-copy"}
		}
	}
	if os.Getenv("DISPLAY") != "" {
		if _, e := exec.LookPath("xclip"); e == nil {
			return []string{"xclip", "-selection", "clipboard", "-o"}, []string{"xclip", "-selection", "clipboard"}
		}
		if _, e := exec.LookPath("xsel"); e == nil {
			return []string{"xsel", "--clipboard", "--output"}, []string{"xsel", "--clipboard", "--input"}
		}
	}
	return nil, nil
}
func (c *Clipboard) Write(s string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Text = s
	_, args := commands()
	if len(args) == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Stdin = strings.NewReader(s)
	return cmd.Run() == nil
}
func (c *Clipboard) Read() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	args, _ := commands()
	if len(args) == 0 {
		return c.Text, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	data, e := exec.CommandContext(ctx, args[0], args[1:]...).Output()
	if e != nil {
		return c.Text, false
	}
	c.Text = string(data)
	return c.Text, true
}
