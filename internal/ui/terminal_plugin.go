package ui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"sunbook/internal/plugin"
	"sunbook/internal/terminal"
	"sunbook/internal/text"
)

type pluginTerminalSnapshot struct {
	id     int
	active bool
	exited bool
	meta   terminal.MetadataSnapshot
}

type runningTerminal struct {
	tab  *terminalTab
	info terminal.Inspection
}

func (a *App) snapshotTerminalsForPlugin() []pluginTerminalSnapshot {
	if len(a.terminals) == 0 {
		return nil
	}
	snaps := make([]pluginTerminalSnapshot, 0, len(a.terminals))
	shellName := filepath.Base(a.cfg.Shell)
	for _, tab := range a.terminals {
		if tab == nil || tab.closed {
			continue
		}
		snap := pluginTerminalSnapshot{
			id:     tab.id,
			active: tab == a.terminalActive,
			exited: tab.exited,
			meta:   terminal.MetadataSnapshot{Shell: shellName},
		}
		if !tab.exited && tab.session != nil {
			snap.meta = tab.session.SnapshotMetadata(a.cfg.Shell)
		}
		snaps = append(snaps, snap)
	}
	return snaps
}

func inspectPluginTerminals(snaps []pluginTerminalSnapshot) []plugin.TerminalInfo {
	out := make([]plugin.TerminalInfo, 0, len(snaps))
	for _, s := range snaps {
		info := plugin.TerminalInfo{
			ID:     s.id,
			Active: s.active,
			Exited: s.exited,
			Shell:  s.meta.Shell,
		}
		if !s.exited {
			insp := terminal.InspectSnapshot(s.meta)
			info.Title = insp.Title
			info.Foreground = insp.Foreground
			info.Agent = insp.Agent
			info.AgentName = insp.AgentName
			info.BracketedPaste = insp.BracketedPaste
			info.AltScreen = insp.AltScreen
		}
		out = append(out, info)
	}
	return out
}

func (a *App) runningTerminals() []runningTerminal {
	var out []runningTerminal
	for _, tab := range a.terminals {
		if tab == nil || tab.closed || tab.exited || tab.session == nil {
			continue
		}
		out = append(out, runningTerminal{
			tab:  tab,
			info: tab.session.Inspect(a.cfg.Shell),
		})
	}
	return out
}

func (a *App) executePluginTerminalAction(out *pluginOutcome) {
	act := out.result.Terminal
	if act == nil {
		return
	}
	running := a.runningTerminals()

	if act.TerminalID > 0 {
		for _, rt := range running {
			if rt.tab.id == act.TerminalID {
				a.deliverToTerminal(rt.tab, rt.info, act, out, false)
				return
			}
		}
		a.notify(fmt.Sprintf("%s: Terminal %d is no longer running", out.name, act.TerminalID))
		return
	}

	if act.ChooseTarget {
		if len(running) == 0 {
			if act.StartIfNeeded {
				a.startAndDeliverToTerminal(act, out, false)
				return
			}
			a.notify(out.name + ": No running SunBook terminal; press F4 to open one")
			return
		}
		a.choosePluginTerminal(running, act, out, "")
		return
	}

	if act.TargetMode == "agent" {
		var agents []runningTerminal
		var activeAgent *runningTerminal
		for i := range running {
			if running[i].info.Agent != "" {
				agents = append(agents, running[i])
				if running[i].tab == a.terminalActive {
					activeAgent = &running[i]
				}
			}
		}
		if activeAgent != nil {
			a.deliverToTerminal(activeAgent.tab, activeAgent.info, act, out, false)
			return
		}
		if len(agents) == 1 {
			a.deliverToTerminal(agents[0].tab, agents[0].info, act, out, false)
			return
		}
		if len(agents) > 1 {
			a.choosePluginTerminal(agents, act, out, "Multiple agents running · select target input box")
			return
		}
		if len(running) > 0 {
			a.choosePluginTerminal(running, act, out, "No AI agent detected · pick a terminal to receive input")
			return
		}
		if act.StartIfNeeded {
			a.startAndDeliverToTerminal(act, out, false)
			return
		}
		a.notify(out.name + ": No running agent terminal; press F4 to open a terminal and start your agent")
		return
	}

	for _, rt := range running {
		if rt.tab == a.terminalActive {
			a.deliverToTerminal(rt.tab, rt.info, act, out, false)
			return
		}
	}
	if len(running) > 0 {
		a.deliverToTerminal(running[0].tab, running[0].info, act, out, false)
		return
	}
	if act.StartIfNeeded {
		a.startAndDeliverToTerminal(act, out, false)
		return
	}
	a.notify(out.name + ": No running SunBook terminal; press F4 to open one")
}

func (a *App) startAndDeliverToTerminal(act *plugin.TerminalAction, out *pluginOutcome, chosenManually bool) {
	prevCount := len(a.terminals)
	a.newTerminal()
	tab := a.terminalActive
	if tab == nil || tab.closed || tab.exited || tab.session == nil || len(a.terminals) == prevCount {
		a.notify(out.name + ": Failed to start a SunBook terminal")
		return
	}
	a.deliverToTerminal(tab, tab.session.Inspect(a.cfg.Shell), act, out, chosenManually)
}

func (a *App) choosePluginTerminal(candidates []runningTerminal, act *plugin.TerminalAction, out *pluginOutcome, subtitle string) {
	sorted := append([]runningTerminal(nil), candidates...)
	preferAgent := act.TargetMode == "agent"
	sort.SliceStable(sorted, func(i, j int) bool {
		if preferAgent && (sorted[i].info.Agent != "") != (sorted[j].info.Agent != "") {
			return sorted[i].info.Agent != ""
		}
		if (sorted[i].tab == a.terminalActive) != (sorted[j].tab == a.terminalActive) {
			return sorted[i].tab == a.terminalActive
		}
		if !preferAgent && (sorted[i].info.Agent != "") != (sorted[j].info.Agent != "") {
			return sorted[i].info.Agent != ""
		}
		return sorted[i].tab.id < sorted[j].tab.id
	})

	items := make([]item, 0, len(sorted)+2)
	for _, candidate := range sorted {
		rt := candidate
		items = append(items, item{
			Label:  terminalChoiceLabel(rt),
			Detail: terminalChoiceDetail(rt, rt.tab == a.terminalActive),
			Action: func() {
				if rt.tab == nil || rt.tab.closed || rt.tab.exited || rt.tab.session == nil {
					a.notify(fmt.Sprintf("%s: Terminal %d is no longer running", out.name, rt.tab.id))
					return
				}
				a.deliverToTerminal(rt.tab, rt.tab.session.Inspect(a.cfg.Shell), act, out, true)
			},
		})
	}
	if act.StartIfNeeded {
		items = append(items, item{
			Label:  "+ Start New Terminal",
			Detail: "Open a new SunBook shell session and send content",
			Action: func() { a.startAndDeliverToTerminal(act, out, true) },
		})
	}
	items = append(items, item{Label: "Cancel"})

	title := out.result.Title
	if title == "" {
		title = "Send to Terminal"
	}
	a.choose(title, items)
	a.modal.AutoHeight = true
	if subtitle != "" {
		a.modal.Subtitle = subtitle
	} else {
		a.modal.Subtitle = "Choose a SunBook terminal or agent input box"
	}
	a.modal.Body = terminalPayloadPreview(act)
}

func (a *App) deliverToTerminal(tab *terminalTab, info terminal.Inspection, act *plugin.TerminalAction, out *pluginOutcome, chosenManually bool) {
	if tab == nil || tab.closed || tab.exited || tab.session == nil {
		a.notify(out.name + ": Target terminal is no longer running")
		return
	}
	payload := act.Text
	if info.Agent != "" && act.AgentText != "" {
		payload = act.AgentText
	}

	prevFocus := a.focus
	a.selectTerminal(tab)
	a.termOffset = 0
	a.layout()
	if a.panelRect.W > 0 && a.panelRect.H > 0 {
		_ = tab.session.Resize(max(1, a.panelRect.W), max(1, a.panelRect.H))
	}
	if !act.Focus {
		a.focus = prevFocus
	}

	err := tab.session.SendInput(payload, terminal.InputOptions{
		BracketedPaste: act.BracketedPaste,
		Submit:         act.Submit,
		Sanitize:       true,
	})
	if err != nil {
		a.notify(out.name + ": " + err.Error())
		return
	}

	notice := formatTerminalDeliveryNotice(tab.id, info, act, out, chosenManually)
	// Replace the terminal action in lastPluginResult with its completion note
	// so invoking Plugins: Show Last Result cannot accidentally send it again.
	a.lastPluginResult = &pluginOutcome{
		id:      out.id,
		command: out.command,
		name:    out.name,
		path:    out.path,
		version: out.version,
		result:  plugin.Result{Message: notice},
	}
	a.notify(out.name + ": " + notice)
}

func terminalChoiceLabel(rt runningTerminal) string {
	name := rt.info.AgentName
	if name == "" {
		name = rt.info.Foreground
	}
	if name == "" {
		name = rt.info.Shell
	}
	return fmt.Sprintf("%d · %s", rt.tab.id, name)
}

func terminalChoiceDetail(rt runningTerminal, active bool) string {
	var parts []string
	if rt.info.AgentName != "" {
		parts = append(parts, "Agent input box")
	} else {
		parts = append(parts, "Terminal")
	}
	if active {
		parts = append(parts, "active")
	}
	if rt.info.BracketedPaste {
		parts = append(parts, "bracketed paste")
	}
	if rt.info.Title != "" && !strings.EqualFold(rt.info.Title, rt.info.AgentName) && !strings.EqualFold(rt.info.Title, rt.info.Foreground) {
		title := rt.info.Title
		if len(title) > 32 {
			title = title[:text.Snap(title, 32)] + "…"
		}
		parts = append(parts, title)
	}
	return strings.Join(parts, " · ")
}

func terminalPayloadPreview(act *plugin.TerminalAction) []string {
	sample := terminal.SanitizeInput(act.Text)
	if sample == "" && act.AgentText != "" {
		sample = terminal.SanitizeInput(act.AgentText)
	}
	lines := strings.Split(strings.TrimRight(sample, "\n"), "\n")
	mode := "insert into input"
	if act.Submit {
		mode = "insert & press Enter"
	}
	body := []string{fmt.Sprintf("Payload: %d line(s), %d bytes · %s", len(lines), len(sample), mode)}
	for i := 0; i < len(lines) && i < 3; i++ {
		line := strings.ReplaceAll(lines[i], "\t", "  ")
		if len(line) > 96 {
			line = line[:text.Snap(line, 96)] + "…"
		}
		body = append(body, "  "+line)
	}
	if len(lines) > 3 {
		body = append(body, fmt.Sprintf("  … and %d more line(s)", len(lines)-3))
	}
	return body
}

func formatTerminalDeliveryNotice(tabID int, info terminal.Inspection, act *plugin.TerminalAction, out *pluginOutcome, chosenManually bool) string {
	if !chosenManually && out.result.Message != "" {
		return out.result.Message
	}
	verb := "Sent to "
	if act.Submit {
		verb = "Sent & submitted to "
	}
	if info.AgentName != "" {
		return fmt.Sprintf("%s%s input box (Terminal %d)", verb, info.AgentName, tabID)
	}
	name := info.Foreground
	if name == "" {
		name = info.Shell
	}
	return fmt.Sprintf("%sTerminal %d (%s)", verb, tabID, name)
}
