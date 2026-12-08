package ui

import (
	"fmt"
	"strings"
	"time"

	"sunbook/internal/lsp"
)

const lspProgressSpinnerInterval = 150 * time.Millisecond

var (
	lspProgressUnicodeSpinner = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	lspProgressASCIISpinner   = []string{"|", "/", "-", "\\"}
)

type lspProgressKey struct {
	ServerKey string
	Token     string
}

type lspProgressItem struct {
	ServerKey  string
	Token      string
	Title      string
	Message    string
	Percentage *int
	Order      uint64
}

func (a *App) handleLSPProgress(serverKey string, ev lsp.ProgressEvent) {
	if serverKey == "" || ev.Token == "" {
		return
	}
	if a.lspProgress == nil {
		a.lspProgress = map[lspProgressKey]*lspProgressItem{}
	}
	key := lspProgressKey{ServerKey: serverKey, Token: ev.Token}
	switch ev.Kind {
	case "begin":
		a.lspProgressSeq++
		title := strings.TrimSpace(ev.Title)
		if title == "" {
			title = serverKey
		}
		var pct *int
		if ev.Percentage != nil {
			v := max(0, min(100, *ev.Percentage))
			pct = &v
		}
		a.lspProgress[key] = &lspProgressItem{
			ServerKey:  serverKey,
			Token:      ev.Token,
			Title:      title,
			Message:    strings.TrimSpace(ev.Message),
			Percentage: pct,
			Order:      a.lspProgressSeq,
		}
		if a.lspProgressDue.IsZero() {
			a.lspProgressDue = time.Now().Add(lspProgressSpinnerInterval)
		}
		a.invalidate()

	case "report":
		it := a.lspProgress[key]
		if it == nil {
			a.lspProgressSeq++
			it = &lspProgressItem{
				ServerKey: serverKey,
				Token:     ev.Token,
				Title:     serverKey,
				Order:     a.lspProgressSeq,
			}
			a.lspProgress[key] = it
		} else {
			a.lspProgressSeq++
			it.Order = a.lspProgressSeq
		}
		if msg := strings.TrimSpace(ev.Message); msg != "" {
			it.Message = msg
		}
		if ev.Percentage != nil {
			v := max(0, min(100, *ev.Percentage))
			it.Percentage = &v
		}
		if a.lspProgressDue.IsZero() {
			a.lspProgressDue = time.Now().Add(lspProgressSpinnerInterval)
		}
		a.invalidate()

	case "end":
		if _, ok := a.lspProgress[key]; ok {
			delete(a.lspProgress, key)
			if len(a.lspProgress) == 0 {
				a.lspProgressDue = zeroTime
			}
			a.invalidate()
		}
	}
}

func (a *App) clearLSPProgressForServer(serverKey string) {
	if len(a.lspProgress) == 0 {
		return
	}
	changed := false
	for k := range a.lspProgress {
		if k.ServerKey == serverKey {
			delete(a.lspProgress, k)
			changed = true
		}
	}
	if len(a.lspProgress) == 0 {
		a.lspProgressDue = zeroTime
	}
	if changed {
		a.invalidate()
	}
}

func (a *App) nextLSPProgressWake(now time.Time) time.Time {
	if len(a.lspProgress) == 0 {
		return zeroTime
	}
	if a.lspProgressDue.IsZero() {
		return now.Add(lspProgressSpinnerInterval)
	}
	return a.lspProgressDue
}

func (a *App) runScheduledLSPProgress(now time.Time) {
	if len(a.lspProgress) == 0 {
		a.lspProgressDue = zeroTime
		return
	}
	if a.lspProgressDue.IsZero() || !now.Before(a.lspProgressDue) {
		a.lspProgressFrame++
		a.lspProgressDue = now.Add(lspProgressSpinnerInterval)
		a.invalidate()
	}
}

func (a *App) lspProgressLabel() string {
	n := len(a.lspProgress)
	if n == 0 {
		return ""
	}
	var latest *lspProgressItem
	for _, it := range a.lspProgress {
		if latest == nil || it.Order > latest.Order {
			latest = it
		}
	}
	if latest == nil {
		return ""
	}
	frames := lspProgressUnicodeSpinner
	if a.effectiveActivityIcons() == "ascii" {
		frames = lspProgressASCIISpinner
	}
	spin := frames[a.lspProgressFrame%len(frames)]
	var sb strings.Builder
	sb.WriteString(spin)
	sb.WriteByte(' ')
	sb.WriteString(latest.Title)
	if latest.Message != "" {
		sb.WriteString(": ")
		sb.WriteString(latest.Message)
	}
	if latest.Percentage != nil {
		fmt.Fprintf(&sb, " (%d%%)", *latest.Percentage)
	}
	if n > 1 {
		fmt.Fprintf(&sb, " (+%d)", n-1)
	}
	return sb.String()
}
