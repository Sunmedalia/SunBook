package ui

import (
	"fmt"
	"path/filepath"
	"slices"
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
	shell := a.effectiveShell()
	shellName := filepath.Base(shell)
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
			snap.meta = tab.session.SnapshotMetadata(shell)
		}
		snaps = append(snaps, snap)
	}
	return snaps
}

func inspectPluginTerminals(snaps []pluginTerminalSnapshot) ([]plugin.TerminalInfo, map[int]terminal.Inspection) {
	out := make([]plugin.TerminalInfo, 0, len(snaps))
	inspections := make(map[int]terminal.Inspection, len(snaps))
	for _, s := range snaps {
		info := plugin.TerminalInfo{
			ID:     s.id,
			Active: s.active,
			Exited: s.exited,
			Shell:  s.meta.Shell,
		}
		if !s.exited {
			insp := terminal.InspectSnapshot(s.meta)
			inspections[s.id] = insp
			info.Title = insp.Title
			info.Foreground = insp.Foreground
			info.Agent = insp.Agent
			info.AgentName = insp.AgentName
			info.BracketedPaste = insp.BracketedPaste
			info.AltScreen = insp.AltScreen
		}
		out = append(out, info)
	}
	return out, inspections
}

func (a *App) runningTerminalsFromCache(cached map[int]terminal.Inspection) []runningTerminal {
	shellName := filepath.Base(a.effectiveShell())
	var out []runningTerminal
	for _, tab := range a.terminals {
		if tab == nil || tab.closed || tab.exited || tab.session == nil {
			continue
		}
		info, ok := cached[tab.id]
		if !ok {
			info = terminal.Inspection{Shell: shellName, Foreground: shellName}
		}
		// Refresh live VT flags directly from UI-owned session state (zero syscalls).
		info.BracketedPaste = tab.session.BracketedPaste
		info.AltScreen = tab.session.AltScreen
		info.Title = tab.session.Title
		out = append(out, runningTerminal{tab: tab, info: info})
	}
	return out
}

// inspectRunningTerminalsAsync resolves process-table metadata off the UI loop
// and invokes done on the UI loop with live terminal tabs.
func (a *App) inspectRunningTerminalsAsync(done func([]runningTerminal)) {
	snaps := a.snapshotTerminalsForPlugin()
	if len(snaps) == 0 {
		done(nil)
		return
	}
	go func() {
		_, inspections := inspectPluginTerminals(snaps)
		a.post(func() {
			done(a.runningTerminalsFromCache(inspections))
		})
	}()
}

func (a *App) executePluginTerminalAction(out *pluginOutcome) {
	if out == nil || out.result.Terminal == nil {
		return
	}
	originFocus := a.focus
	if out.terminalInspections != nil {
		cached := out.terminalInspections
		out.terminalInspections = nil
		a.resolvePluginTerminalAction(out, a.runningTerminalsFromCache(cached), originFocus)
		return
	}
	a.inspectRunningTerminalsAsync(func(running []runningTerminal) {
		if a.modal != nil {
			a.notify("Plugin terminal action ready; close this dialog, then F1 → Plugins: Show Last Result")
			return
		}
		a.resolvePluginTerminalAction(out, running, originFocus)
	})
}

func (a *App) resolvePluginTerminalAction(out *pluginOutcome, running []runningTerminal, originFocus string) {
	act := out.result.Terminal
	if act == nil {
		return
	}

	if act.TerminalID > 0 {
		for _, rt := range running {
			if rt.tab.id == act.TerminalID {
				a.prepareTerminalDelivery(rt, act, out, false, originFocus)
				return
			}
		}
		a.notify(fmt.Sprintf("%s: Terminal %d is no longer running", out.name, act.TerminalID))
		return
	}

	if act.ChooseTarget {
		if len(running) == 0 {
			if act.StartIfNeeded {
				a.confirmStartAndDeliver(act, out, false, originFocus)
				return
			}
			a.notify(out.name + ": No running SunBook terminal; press F4 to open one")
			return
		}
		if act.TargetMode == "agent" {
			agents := filterAgentTerminals(running, act)
			if len(agents) > 0 {
				a.choosePluginTerminal(agents, act, out, "Multiple agents running · select target input box", originFocus)
				return
			}
			a.choosePluginTerminal(running, act, out, "No AI agent detected · pick a terminal to receive input", originFocus)
			return
		}
		a.choosePluginTerminal(running, act, out, "", originFocus)
		return
	}

	if act.TargetMode == "agent" {
		agents := filterAgentTerminals(running, act)
		var activeAgent *runningTerminal
		for i := range agents {
			if agents[i].tab == a.terminalActive {
				activeAgent = &agents[i]
				break
			}
		}
		if activeAgent != nil {
			a.prepareTerminalDelivery(*activeAgent, act, out, false, originFocus)
			return
		}
		if len(agents) == 1 {
			a.prepareTerminalDelivery(agents[0], act, out, false, originFocus)
			return
		}
		if len(agents) > 1 {
			a.choosePluginTerminal(agents, act, out, "Multiple agents running · select target input box", originFocus)
			return
		}
		if len(running) > 0 {
			a.choosePluginTerminal(running, act, out, "No AI agent detected · pick a terminal to receive input", originFocus)
			return
		}
		if act.StartIfNeeded {
			a.confirmStartAndDeliver(act, out, false, originFocus)
			return
		}
		a.notify(out.name + ": No running agent terminal; press F4 to open a terminal and start your agent")
		return
	}

	for _, rt := range running {
		if rt.tab == a.terminalActive {
			a.prepareTerminalDelivery(rt, act, out, false, originFocus)
			return
		}
	}
	if len(running) > 0 {
		a.prepareTerminalDelivery(running[0], act, out, false, originFocus)
		return
	}
	if act.StartIfNeeded {
		a.confirmStartAndDeliver(act, out, false, originFocus)
		return
	}
	a.notify(out.name + ": No running SunBook terminal; press F4 to open one")
}

func isTargetAgent(tabID int, info terminal.Inspection, act *plugin.TerminalAction) bool {
	if info.Agent != "" {
		return true
	}
	return act != nil && slices.Contains(act.AgentTerminalIDs, tabID)
}

func filterAgentTerminals(running []runningTerminal, act *plugin.TerminalAction) []runningTerminal {
	var agents []runningTerminal
	for _, rt := range running {
		if isTargetAgent(rt.tab.id, rt.info, act) {
			agents = append(agents, rt)
		}
	}
	return agents
}

func effectiveBracketedPaste(tab *terminalTab, act *plugin.TerminalAction) bool {
	if act != nil && act.BracketedPaste != nil {
		return *act.BracketedPaste
	}
	if tab != nil && tab.session != nil {
		return tab.session.BracketedPaste
	}
	return false
}

func isUnbracketedMultiline(clean string, useBracketed, submit bool) bool {
	if submit || useBracketed {
		return false
	}
	return strings.Contains(strings.TrimRight(clean, "\n"), "\n")
}

func terminalShellBaseName(shell string) string {
	s := strings.TrimSpace(shell)
	if idx := strings.LastIndexAny(s, `/\`); idx >= 0 {
		s = s[idx+1:]
	}
	return s
}

func terminalShellFamily(shell string) string {
	name := strings.TrimPrefix(terminalShellBaseName(shell), "-")
	name = strings.TrimSuffix(strings.ToLower(name), ".exe")
	switch name {
	case "bash", "zsh", "sh", "fish", "ash", "dash", "ksh", "csh", "tcsh":
		return "posix"
	case "cmd":
		return "cmd"
	case "pwsh", "powershell":
		return "powershell"
	}
	return ""
}

func payloadForTarget(shell string, isAgent bool, act *plugin.TerminalAction) (string, string) {
	if act == nil {
		return "", ""
	}
	if isAgent && act.AgentText != "" {
		return act.AgentText, ""
	}
	if family := terminalShellFamily(shell); family != "" {
		if errMsg := act.ShellErrors[family]; errMsg != "" {
			return "", errMsg
		}
		if specific := act.ShellTexts[family]; specific != "" {
			return specific, ""
		}
	}
	return act.Text, ""
}

func flattenSingleLine(clean string) string {
	trimmed := strings.TrimRight(clean, "\n")
	return strings.ReplaceAll(trimmed, "\n", " ")
}

func (a *App) prepareTerminalDelivery(rt runningTerminal, act *plugin.TerminalAction, out *pluginOutcome, chosenManually bool, originFocus string) {
	if rt.tab == nil || rt.tab.closed || rt.tab.exited || rt.tab.session == nil {
		a.notify(out.name + ": Target terminal is no longer running")
		return
	}
	// Refresh live VT flags directly from UI-owned session state (zero syscalls).
	rt.info.BracketedPaste = rt.tab.session.BracketedPaste
	rt.info.AltScreen = rt.tab.session.AltScreen
	rt.info.Title = rt.tab.session.Title

	isAgent := isTargetAgent(rt.tab.id, rt.info, act)
	payload, shellErr := payloadForTarget(rt.info.Shell, isAgent, act)
	if shellErr != "" {
		a.notify(out.name + ": " + shellErr)
		return
	}
	clean := terminal.SanitizeInput(payload)
	useBracketed := effectiveBracketedPaste(rt.tab, act)
	unbracketedMulti := isUnbracketedMultiline(clean, useBracketed, act.Submit)

	if !act.Submit && !unbracketedMulti {
		a.deliverToTerminal(rt.tab, rt.info, payload, act, out, chosenManually, false, originFocus)
		return
	}
	a.confirmTerminalDelivery(rt, payload, clean, useBracketed, unbracketedMulti, act, out, chosenManually, originFocus)
}

func (a *App) confirmTerminalDelivery(rt runningTerminal, payload, clean string, useBracketed, unbracketedMulti bool, act *plugin.TerminalAction, out *pluginOutcome, chosenManually bool, originFocus string) {
	targetDesc := terminalTargetDescription(rt.tab.id, rt.info, isTargetAgent(rt.tab.id, rt.info, act))
	title := "Confirm Terminal Input"
	body := []string{"Target: " + targetDesc}
	var items []item

	if act.Submit {
		title = "Confirm Send & Submit"
		body = append(body, "Warning: Enter will be pressed to execute/submit in an unsandboxed terminal.")
		items = append(items, item{
			Label:  "Send & submit (Enter)",
			Detail: "deliver payload and press Enter",
			Action: func() {
				a.deliverToTerminal(rt.tab, rt.info, payload, act, out, chosenManually, true, originFocus)
			},
		})
		if !isUnbracketedMultiline(clean, useBracketed, false) {
			noSubmit := *act
			noSubmit.Submit = false
			items = append(items, item{
				Label:  "Insert only (without Enter)",
				Detail: "place in terminal input without submitting",
				Action: func() {
					a.deliverToTerminal(rt.tab, rt.info, payload, &noSubmit, out, true, false, originFocus)
				},
			})
		}
	} else if unbracketedMulti {
		title = "Confirm Multi-Line Terminal Input"
		body = append(body, "Warning: target terminal has not enabled bracketed paste (?2004); multi-line lines will execute immediately.")
		items = append(items,
			item{
				Label:  "Send anyway (lines will execute)",
				Detail: "write raw multi-line text to terminal",
				Action: func() {
					a.deliverToTerminal(rt.tab, rt.info, payload, act, out, chosenManually, true, originFocus)
				},
			},
			item{
				Label:  "Send as single line (no Enter)",
				Detail: "replace internal newlines with spaces",
				Action: func() {
					a.deliverToTerminal(rt.tab, rt.info, flattenSingleLine(clean), act, out, true, false, originFocus)
				},
			},
		)
	}
	items = append(items, item{Label: "Cancel"})

	body = append(body, terminalPayloadPreviewForText(clean, act.Submit)...)
	a.choose(title, items)
	a.modal.AutoHeight = true
	a.modal.Subtitle = out.name + " · review before sending to unsandboxed terminal"
	a.modal.Body = body
}

func (a *App) confirmStartAndDeliver(act *plugin.TerminalAction, out *pluginOutcome, chosenManually bool, originFocus string) {
	shell := a.effectiveShell()
	shellName := terminalShellBaseName(shell)
	if shellName == "" {
		shellName = filepath.Base(shell)
	}
	payload, shellErr := payloadForTarget(shell, false, act)
	if shellErr != "" {
		a.notify(out.name + ": " + shellErr)
		return
	}
	clean := terminal.SanitizeInput(payload)
	useBracketed := act.BracketedPaste != nil && *act.BracketedPaste
	unbracketedMulti := isUnbracketedMultiline(clean, useBracketed, act.Submit)

	// If the user explicitly clicked "+ Start New Terminal" in the chooser modal
	// and the payload is safe single-line non-submit, start and insert right away.
	if chosenManually && !act.Submit && !unbracketedMulti {
		a.startAndDeliverToTerminal(payload, act, out, true, false, originFocus)
		return
	}

	title := "Confirm New Terminal & Send"
	body := []string{
		fmt.Sprintf("Target: New unsandboxed SunBook shell (%s)", shellName),
		"Warning: starts a new unsandboxed host shell.",
	}
	var items []item
	if act.Submit {
		title = "Confirm New Terminal & Run"
		body = append(body, "Warning: Enter will be pressed to execute/submit in the new shell.")
		items = append(items, item{
			Label:  "Start shell & submit (Enter)",
			Detail: "open new shell and press Enter",
			Action: func() {
				a.startAndDeliverToTerminal(payload, act, out, chosenManually, true, originFocus)
			},
		})
	} else if unbracketedMulti {
		body = append(body, "Warning: newly started shells have not enabled bracketed paste (?2004) yet; multi-line lines will execute immediately.")
		items = append(items,
			item{
				Label:  "Start shell & send anyway (lines will execute)",
				Detail: "open new shell and write multi-line text",
				Action: func() {
					a.startAndDeliverToTerminal(payload, act, out, chosenManually, true, originFocus)
				},
			},
			item{
				Label:  "Start shell & send as single line",
				Detail: "replace internal newlines with spaces (no Enter)",
				Action: func() {
					a.startAndDeliverToTerminal(flattenSingleLine(clean), act, out, true, false, originFocus)
				},
			},
		)
	} else {
		items = append(items, item{
			Label:  "Start shell & insert text",
			Detail: "open new shell without pressing Enter",
			Action: func() {
				a.startAndDeliverToTerminal(payload, act, out, chosenManually, false, originFocus)
			},
		})
	}
	items = append(items, item{Label: "Cancel"})
	body = append(body, terminalPayloadPreviewForText(clean, act.Submit)...)
	a.choose(title, items)
	a.modal.AutoHeight = true
	a.modal.Subtitle = out.name + " · confirm starting an unsandboxed shell"
	a.modal.Body = body
}

func (a *App) startAndDeliverToTerminal(payload string, act *plugin.TerminalAction, out *pluginOutcome, chosenManually, allowUnbracketedMultiline bool, originFocus string) {
	prevCount := len(a.terminals)
	a.newTerminal()
	tab := a.terminalActive
	if tab == nil || tab.closed || tab.exited || tab.session == nil || len(a.terminals) == prevCount {
		if !act.Focus {
			a.focus = originFocus
		}
		a.notify(out.name + ": Failed to start a SunBook terminal")
		return
	}
	shellName := filepath.Base(a.effectiveShell())
	info := terminal.Inspection{
		Shell:          shellName,
		Foreground:     shellName,
		Title:          tab.session.Title,
		BracketedPaste: tab.session.BracketedPaste,
		AltScreen:      tab.session.AltScreen,
	}
	a.deliverToTerminal(tab, info, payload, act, out, chosenManually, allowUnbracketedMultiline, originFocus)
}

func (a *App) choosePluginTerminal(candidates []runningTerminal, act *plugin.TerminalAction, out *pluginOutcome, subtitle, originFocus string) {
	sorted := append([]runningTerminal(nil), candidates...)
	preferAgent := act.TargetMode == "agent"
	sort.SliceStable(sorted, func(i, j int) bool {
		iAgent := isTargetAgent(sorted[i].tab.id, sorted[i].info, act)
		jAgent := isTargetAgent(sorted[j].tab.id, sorted[j].info, act)
		if preferAgent && iAgent != jAgent {
			return iAgent
		}
		if (sorted[i].tab == a.terminalActive) != (sorted[j].tab == a.terminalActive) {
			return sorted[i].tab == a.terminalActive
		}
		if !preferAgent && iAgent != jAgent {
			return iAgent
		}
		return sorted[i].tab.id < sorted[j].tab.id
	})

	items := make([]item, 0, len(sorted)+2)
	for _, candidate := range sorted {
		rt := candidate
		agent := isTargetAgent(rt.tab.id, rt.info, act)
		detail := terminalChoiceDetail(rt, rt.tab == a.terminalActive, agent)
		if _, shellErr := payloadForTarget(rt.info.Shell, agent, act); shellErr != "" {
			detail += " · unsupported path for shell"
		}
		items = append(items, item{
			Label:  terminalChoiceLabel(rt, agent),
			Detail: detail,
			Action: func() {
				if rt.tab == nil || rt.tab.closed || rt.tab.exited || rt.tab.session == nil {
					a.notify(fmt.Sprintf("%s: Terminal %d is no longer running", out.name, rt.tab.id))
					return
				}
				a.prepareTerminalDelivery(rt, act, out, true, originFocus)
			},
		})
	}
	if act.StartIfNeeded {
		newDetail := "Open a new SunBook shell session and send content"
		if _, shellErr := payloadForTarget(a.effectiveShell(), false, act); shellErr != "" {
			newDetail += " · unsupported path for shell"
		}
		items = append(items, item{
			Label:  "+ Start New Terminal",
			Detail: newDetail,
			Action: func() { a.confirmStartAndDeliver(act, out, true, originFocus) },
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
	a.modal.Body = terminalPayloadPreview(sorted, act)
}

func (a *App) deliverToTerminal(tab *terminalTab, info terminal.Inspection, payload string, act *plugin.TerminalAction, out *pluginOutcome, chosenManually, allowUnbracketedMultiline bool, originFocus string) {
	if tab == nil || tab.closed || tab.exited || tab.session == nil {
		a.notify(out.name + ": Target terminal is no longer running")
		return
	}

	a.selectTerminal(tab)
	a.termOffset = 0
	a.layout()
	r := a.panelRect
	if owner := a.paneForTerminalTab(tab); owner != nil && owner.BodyRect.W > 0 && owner.BodyRect.H > 0 {
		r = owner.BodyRect
	}
	if r.W > 0 && r.H > 0 {
		_ = tab.session.Resize(max(1, r.W), max(1, r.H))
	}
	if !act.Focus {
		a.focus = originFocus
	}

	err := tab.session.SendInput(payload, terminal.InputOptions{
		BracketedPaste:            act.BracketedPaste,
		Submit:                    act.Submit,
		Sanitize:                  true,
		AllowUnbracketedMultiline: allowUnbracketedMultiline,
	})
	if err != nil {
		a.notify(out.name + ": " + err.Error())
		return
	}

	notice := formatTerminalDeliveryNotice(tab.id, info, isTargetAgent(tab.id, info, act), act, out, chosenManually)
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

func terminalChoiceLabel(rt runningTerminal, agent bool) string {
	name := rt.info.AgentName
	if name == "" && agent && rt.info.Title != "" {
		name = rt.info.Title
	}
	if name == "" {
		name = rt.info.Foreground
	}
	if name == "" {
		name = rt.info.Shell
	}
	return fmt.Sprintf("%d · %s", rt.tab.id, name)
}

func terminalChoiceDetail(rt runningTerminal, active, agent bool) string {
	var parts []string
	if agent {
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

func terminalTargetDescription(tabID int, info terminal.Inspection, agent bool) string {
	if agent {
		name := info.AgentName
		if name == "" && info.Title != "" {
			name = info.Title
		}
		if name == "" {
			name = info.Foreground
		}
		if name == "" {
			name = "Agent"
		}
		return fmt.Sprintf("%s input box (Terminal %d)", name, tabID)
	}
	name := info.Foreground
	if name == "" {
		name = info.Shell
	}
	return fmt.Sprintf("Terminal %d (%s)", tabID, name)
}

func terminalPayloadPreview(candidates []runningTerminal, act *plugin.TerminalAction) []string {
	var raw string
	for _, rt := range candidates {
		if rt.tab == nil {
			continue
		}
		p, errMsg := payloadForTarget(rt.info.Shell, isTargetAgent(rt.tab.id, rt.info, act), act)
		if errMsg == "" && p != "" {
			raw = p
			break
		}
	}
	if raw == "" {
		raw = act.Text
		if raw == "" {
			raw = act.AgentText
		}
	}
	sample := terminal.SanitizeInput(raw)
	body := terminalPayloadPreviewForText(sample, act.Submit)
	if len(body) > 0 && (len(act.ShellTexts) > 0 || len(act.ShellErrors) > 0) {
		body[0] += " · quoted per target shell"
	}
	return body
}

func terminalPayloadPreviewForText(sample string, submit bool) []string {
	lines := strings.Split(strings.TrimRight(sample, "\n"), "\n")
	mode := "insert into input"
	if submit {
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

func formatTerminalDeliveryNotice(tabID int, info terminal.Inspection, agent bool, act *plugin.TerminalAction, out *pluginOutcome, chosenManually bool) string {
	if !chosenManually && out.result.Message != "" {
		return out.result.Message
	}
	verb := "Sent to "
	if act.Submit {
		verb = "Sent & submitted to "
	}
	return verb + terminalTargetDescription(tabID, info, agent)
}
