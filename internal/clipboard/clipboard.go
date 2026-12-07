package clipboard

import (
	"os"
	"sync"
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
	return !platformClipboardAvailable()
}

// SetInternal records s in the process-local clipboard without invoking any
// external helper.
func (c *Clipboard) SetInternal(s string) {
	c.mu.Lock()
	c.Text = s
	c.mu.Unlock()
}

func (c *Clipboard) Write(s string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Text = s
	return platformClipboardWrite(s)
}
func (c *Clipboard) Read() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	text, ok := platformClipboardRead()
	if !ok {
		return c.Text, false
	}
	c.Text = text
	return c.Text, true
}
