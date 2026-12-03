package terminal

import "testing"

func TestDetectIconCapabilities(t *testing.T) {
	envFrom := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}

	cases := []struct {
		name         string
		goos         string
		env          map[string]string
		wantFile     string
		wantActivity string
		wantNerd     bool
		wantUnicode  bool
		wantOverride bool
	}{
		{
			name:         "ghostty bundles nerd font",
			goos:         "darwin",
			env:          map[string]string{"TERM": "xterm-ghostty", "TERM_PROGRAM": "ghostty"},
			wantFile:     "nerd",
			wantActivity: "nerd",
			wantNerd:     true,
			wantUnicode:  true,
		},
		{
			name:         "wezterm bundles nerd font",
			goos:         "linux",
			env:          map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "WezTerm"},
			wantFile:     "nerd",
			wantActivity: "nerd",
			wantNerd:     true,
			wantUnicode:  true,
		},
		{
			name:         "warp bundles nerd font",
			goos:         "darwin",
			env:          map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "WarpTerminal"},
			wantFile:     "nerd",
			wantActivity: "nerd",
			wantNerd:     true,
			wantUnicode:  true,
		},
		{
			name:         "apple terminal avoids nerd tofu",
			goos:         "darwin",
			env:          map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "Apple_Terminal", "LANG": "en_US.UTF-8"},
			wantFile:     "expressive",
			wantActivity: "unicode",
			wantNerd:     false,
			wantUnicode:  true,
		},
		{
			name:         "iterm2 without confirmed nerd uses safe defaults",
			goos:         "darwin",
			env:          map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "iTerm.app"},
			wantFile:     "expressive",
			wantActivity: "unicode",
			wantNerd:     false,
			wantUnicode:  true,
		},
		{
			name:         "windows terminal uses expressive and unicode",
			goos:         "windows",
			env:          map[string]string{"WT_SESSION": "abc"},
			wantFile:     "expressive",
			wantActivity: "unicode",
			wantNerd:     false,
			wantUnicode:  true,
		},
		{
			name:         "ssh session uses classic and unicode",
			goos:         "linux",
			env:          map[string]string{"TERM": "xterm-256color", "SSH_TTY": "/dev/pts/1", "LANG": "en_US.UTF-8"},
			wantFile:     "classic",
			wantActivity: "unicode",
			wantNerd:     false,
			wantUnicode:  true,
		},
		{
			name:         "generic linux avoids unconfirmed emoji and nerd",
			goos:         "linux",
			env:          map[string]string{"TERM": "xterm-256color", "LANG": "en_US.UTF-8"},
			wantFile:     "classic",
			wantActivity: "unicode",
			wantNerd:     false,
			wantUnicode:  true,
		},
		{
			name:         "linux console falls back to ascii",
			goos:         "linux",
			env:          map[string]string{"TERM": "linux", "LANG": "en_US.UTF-8"},
			wantFile:     "classic",
			wantActivity: "ascii",
			wantNerd:     false,
			wantUnicode:  false,
		},
		{
			name:         "dumb term falls back to ascii",
			goos:         "darwin",
			env:          map[string]string{"TERM": "dumb"},
			wantFile:     "classic",
			wantActivity: "ascii",
			wantNerd:     false,
			wantUnicode:  false,
		},
		{
			name:         "C locale falls back to ascii",
			goos:         "linux",
			env:          map[string]string{"TERM": "xterm-256color", "LC_ALL": "C"},
			wantFile:     "classic",
			wantActivity: "ascii",
			wantNerd:     false,
			wantUnicode:  false,
		},
		{
			name:         "SUNBOOK_ICONS=nerd overrides apple terminal",
			goos:         "darwin",
			env:          map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "Apple_Terminal", "SUNBOOK_ICONS": "nerd"},
			wantFile:     "nerd",
			wantActivity: "nerd",
			wantNerd:     true,
			wantUnicode:  true,
			wantOverride: true,
		},
		{
			name:         "SUNBOOK_ICONS=ascii overrides ghostty",
			goos:         "darwin",
			env:          map[string]string{"TERM": "xterm-ghostty", "TERM_PROGRAM": "ghostty", "SUNBOOK_ICONS": "ascii"},
			wantFile:     "classic",
			wantActivity: "ascii",
			wantNerd:     false,
			wantUnicode:  false,
			wantOverride: true,
		},
		{
			name:         "NERD_FONT=0 disables bundled nerd detection",
			goos:         "darwin",
			env:          map[string]string{"TERM": "xterm-ghostty", "TERM_PROGRAM": "ghostty", "NERD_FONT": "0"},
			wantFile:     "expressive",
			wantActivity: "unicode",
			wantNerd:     false,
			wantUnicode:  true,
		},
		{
			name:         "NERD_FONT=1 enables nerd in ssh",
			goos:         "linux",
			env:          map[string]string{"TERM": "xterm-256color", "SSH_TTY": "/dev/pts/1", "NERD_FONT": "1"},
			wantFile:     "nerd",
			wantActivity: "nerd",
			wantNerd:     true,
			wantUnicode:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DetectIconCapabilities(envFrom(tc.env), tc.goos)
			if got.FileIcons != tc.wantFile || got.ActivityIcons != tc.wantActivity || got.NerdFont != tc.wantNerd || got.Unicode != tc.wantUnicode || got.ExplicitOverride != tc.wantOverride {
				t.Fatalf("got %+v, want file=%q activity=%q nerd=%v unicode=%v override=%v", got, tc.wantFile, tc.wantActivity, tc.wantNerd, tc.wantUnicode, tc.wantOverride)
			}
			if got.Terminal == "" || got.Reason == "" {
				t.Fatalf("expected non-empty terminal and reason, got %+v", got)
			}
		})
	}
}
