package ui

import (
	"image/color"
	"sync"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/terminal"
)

// terminalState owns integrated terminal sessions, tabs, scrollback mirrors,
// menu/find overlays, and terminal mouse/selection drag state.
type terminalState struct {
	termPrefix          string
	term                *terminal.Session
	termOffset          int
	termScrollTop       int
	termExited          bool
	termSeq             int
	terminals           []*terminalTab
	terminalActive      *terminalTab
	terminalMenu        *terminalMenu
	termFind            *terminalFind
	termFindDue         time.Time
	termColorCache      map[color.Color]tcell.Color
	termPasteReady      bool
	termCopySeq         int
	termFocusedSession  *terminal.Session
	termInspecting      bool
	termWake            chan struct{}
	closingTerminals    *sync.WaitGroup
	termMouseDrag       termMouseDragState
	termMouseSuppressed tcell.ButtonMask
	termSelectDrag      termSelectDragState
}

func newTerminalState() terminalState {
	return terminalState{
		termWake:         make(chan struct{}, 1),
		closingTerminals: &sync.WaitGroup{},
	}
}
