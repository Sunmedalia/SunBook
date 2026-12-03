package daemon

import (
	"os"
	"sync"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/terminal"
)

// screenInitMu serializes terminal capability environment updates and tScreen.Init
// across sequential or overlapping client handshakes.
var screenInitMu sync.Mutex

// InitRemoteScreen creates and initializes a tcell.Screen backed by ColorTty(rt)
// using the attaching client's terminal capability environment variables.
func InitRemoteScreen(rt *RemoteTty, env map[string]string) (tcell.Screen, *terminal.ColorTty, error) {
	screenInitMu.Lock()
	defer screenInitMu.Unlock()

	if env != nil {
		applyClientEnv(env)
	}
	var opts []tcell.TerminfoScreenOption
	if termName := env["TERM"]; termName != "" {
		opts = append(opts, tcell.OptTerm(termName))
	}
	colorTTY := terminal.NewColorTty(rt)
	screen, err := tcell.NewTerminfoScreenFromTty(colorTTY, opts...)
	if err != nil {
		return nil, nil, err
	}
	if err := screen.Init(); err != nil {
		return nil, nil, err
	}
	return screen, colorTTY, nil
}

func applyClientEnv(env map[string]string) {
	for _, key := range clientEnvAllowlist {
		if val, ok := env[key]; ok {
			_ = os.Setenv(key, val)
		} else {
			_ = os.Unsetenv(key)
		}
	}
}
