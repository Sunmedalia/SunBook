package terminal

import "github.com/gdamore/tcell/v3"

// EventInputOverflow reports that the terminal could not queue all keyboard input.
type EventInputOverflow struct {
	tcell.EventTime
}
