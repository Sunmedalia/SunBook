package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sunbook/internal/clipboard"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/text"
)

func (a *App) registerCommands() {
	a.commands = []command{
		{"file.new", "File: New File…", "ctrl+n", a.newFile},
		{"file.newFolder", "File: New Folder…", "ctrl+shift+n", a.newFolder},
		{"file.newUntitled", "File: New Untitled File", "", func() { a.newUntitled(a.newFileDirectory()) }},
		{"file.open", "File: Open File or Folder…", "ctrl+o", a.fileOpen},
		{"file.quickOpen", "File: Quick Open…", "ctrl+p", a.quickOpen},
		{"file.folder", "File: Open Folder…", "", a.switchWorkspace},
		{"file.save", "File: Save", "ctrl+s", func() { a.save(a.view().Doc, nil) }},
		{"file.saveAs", "File: Save As…", "ctrl+shift+s", func() { a.saveAs(a.view().Doc, nil) }},
		{"file.saveAll", "File: Save All", "", a.saveAll},
		{"file.close", "File: Close Tab", "ctrl+w", func() {
			if a.activeEditorShowsSettings() {
				a.closeSettingsTab()
				return
			}
			a.closeTabInPane(a.activeEditorPane(), a.view().Doc)
		}},
		{"file.editPreview", "File: Edit Preview Tab", "", a.editPreviewDocument},
		{"file.rename", "File: Rename…", "", a.renameFile},
		{"file.delete", "File: Delete Current File…", "", func() { a.confirmDeleteFile(a.view().Doc.Path) }},
		{"explorer.rename", "Explorer: Rename Selected…", "", a.renameExplorerSelected},
		{"explorer.move", "Explorer: Move / Copy Selected…", "", a.moveOrCopyExplorerSelected},
		{"explorer.delete", "Explorer: Delete Selected File…", "", a.deleteExplorerFile},
		{"file.reload", "File: Reload from Disk", "", a.reload},
		{"app.quit", "Quit SunBook", "ctrl+q", a.confirmExit},
		{"session.detach", "Session: Detach to Background", "", a.detachToBackground},
		{"session.quitCompletely", "Session: Quit Completely (Stop Daemon)", "", a.confirmQuitDocuments},
		{"session.daemons", "Session: Manage Background Daemons…", "", a.manageBackgroundDaemons},
		{"app.commands", "Show Command Palette", "ctrl+shift+p", a.palette},
		{"app.help", "Help: Keyboard Shortcuts", "", a.help},
		{"plugins.configure", "Plugins: Configure Plugin…", "", a.configurePlugins},
		{"plugins.run", "Plugins: Run Command…", "", a.runPluginLauncher},
		{"plugins.manage", "Plugins: Manage Installed Plugins", "ctrl+shift+x", func() { a.showSidebar("Plugins") }},
		{"plugins.lastResult", "Plugins: Show Last Result", "", a.showLastPluginResult},
		{"plugins.reviewEdits", "Plugins: Review / Select Proposed Edits…", "", a.reviewPluginEditsCommand},
		{"plugins.previewApply", "Plugins: Format / Refresh Preview", "", a.applyPluginSplit},
		{"plugins.previewSyncScroll", "Plugins: Toggle Preview Sync Scroll", "", a.toggleMarkdownPreviewSyncScroll},
		{"plugins.previewToggle", "Plugins: Toggle Preview Source / Reading", "", a.togglePluginSplitMode},
		{"plugins.previewCopy", "Plugins: Copy Preview Content", "", a.copyPluginSplit},
		{"plugins.previewConfigure", "Plugins: Configure Preview Plugin…", "", a.configurePluginSplit},
		{"plugins.previewClose", "Plugins: Close Preview", "", func() {
			if a.pluginPreview() != nil {
				a.closePluginSplit()
			}
		}},
		{"plugins.store.show", "Plugins: Show Store", "", a.showPluginStore},
		{"plugins.store", "Plugins: Browse Store…", "", a.openPluginStore},
		{"plugins.install", "Plugins: Install Local Plugin…", "", a.installPlugin},
		{"plugins.refresh", "Plugins: Refresh Installed Plugins", "", a.refreshPlugins},
		{"plugins.clearFilter", "Plugins: Clear Filter", "", func() { a.setPluginFilter(""); a.focus = "plugins" }},
		{"plugins.selectedRun", "Plugins: Run Selected Plugin", "", a.selectedPluginRun},
		{"plugins.selectedToggle", "Plugins: Enable / Disable Selected Plugin", "", a.selectedPluginToggle},
		{"plugins.selectedConfigure", "Plugins: Configure Selected Plugin", "", a.selectedPluginConfigure},
		{"plugins.selectedRestart", "Plugins: Restart Selected Plugin", "", a.selectedPluginRestart},
		{"plugins.selectedLogs", "Plugins: View Health & Logs", "", a.selectedPluginLogs},
		{"plugins.selectedRemove", "Plugins: Remove Selected Plugin…", "", a.selectedPluginRemove},
		{"plugins.selectedDetails", "Plugins: Open Plugin Menu", "", a.pluginDetails},
		{"activity.plugins", "Activity: Toggle Plugins", "", func() { a.toggleSidebarView("Plugins") }},
		{"app.settings", "Preferences: Settings…", "", func() {
			if a.inADEMode() {
				a.adeEnsureStage(adeStageCode)
			}
			a.settings()
		}},
		{"app.openConfig", "Preferences: Open config.json", "", func() { a.openConfigJSON(false) }},
		{"app.restoreSession", "Preferences: Toggle Session Restore", "", a.toggleRestoreSession},
		{"view.copyMode", "View: Toggle Content Copy Mode (select & copy inside content boxes)", "alt+m", a.toggleCopyMode},
		{"view.copySheet", "View: Open Native Copy Sheet (clean full-screen browser select)", "alt+c", a.openCopySheetCommand},
		{"view.copyModeNativeSheet", "Preferences: Copy Mode Native Sheet…", "", a.chooseCopyModeNativeSheet},
		{"view.mouseCapture", "Preferences: Toggle Mouse Capture (native terminal select & copy)", "alt+shift+m", a.toggleMouseCapture},
		{"view.compactUI", "Preferences: Toggle Compact UI", "", a.toggleCompactUI},
		{"view.overviewRuler", "View: Toggle Scrollbar Overview Ruler", "", a.toggleOverviewRuler},
		{"view.stickyScroll", "View: Toggle Sticky Scroll", "", a.toggleStickyScroll},
		{"view.fileIcons", "Preferences: File Icon Theme…", "", a.chooseFileIcons},
		{"view.actionIcons", "Preferences: Button & Sidebar Icons…", "", a.chooseActionIcons},
		{"app.doctor", "Help: Dependency Check", "", a.showDoctor},
		{"app.checkUpdate", "SunBook: Check for Updates…", "", a.openAppUpdater},
		{"edit.undo", "Edit: Undo", "ctrl+z", func() {
			if a.requireEditorWritable() {
				return
			}
			a.cancelCompletionAcceptForDoc(a.view().Doc)
			a.snippetInUndoRedo = true
			if a.view().Undo(false) {
				a.changed(a.view().Doc)
			}
			a.snippetInUndoRedo = false
		}},
		{"edit.redo", "Edit: Redo", "ctrl+y", func() {
			if a.requireEditorWritable() {
				return
			}
			a.cancelCompletionAcceptForDoc(a.view().Doc)
			a.snippetInUndoRedo = true
			if a.view().Undo(true) {
				a.changed(a.view().Doc)
			}
			a.snippetInUndoRedo = false
		}},
		{"edit.copy", "Edit: Copy", "ctrl+c", a.copy},
		{"edit.cut", "Edit: Cut", "ctrl+x", a.cut},
		{"edit.paste", "Edit: Paste", "ctrl+v", a.readClipboard},
		{"edit.selectAll", "Edit: Select All", "ctrl+a", func() { a.view().Selections = []text.Selection{{Anchor: 0, Head: a.view().Doc.Buffer.Len()}} }},
		{"edit.selectNext", "Edit: Add Next Match", "ctrl+d", func() { a.view().SelectNext() }},
		{"edit.addCursorBelow", "Edit: Add Cursor Below", "ctrl+alt+down", func() { a.addCursor(1) }},
		{"edit.addCursorAbove", "Edit: Add Cursor Above", "ctrl+alt+up", func() { a.addCursor(-1) }},
		{"edit.comment", "Edit: Toggle Line Comment", "ctrl+/", a.toggleComment},
		{"edit.indent", "Edit: Indent Lines", "", func() { a.indent(false) }},
		{"edit.outdent", "Edit: Outdent Lines", "shift+tab", func() { a.indent(true) }},
		{"edit.moveUp", "Edit: Move Lines Up", "alt+up", func() { a.moveLines(-1) }},
		{"edit.moveDown", "Edit: Move Lines Down", "alt+down", func() { a.moveLines(1) }},
		{"edit.autoPairs", "Edit: Toggle Auto-Pairs", "", a.toggleAutoPairs},
		{"edit.expandSelection", "Selection: Expand Selection", "alt+shift+right", a.expandSelection},
		{"edit.shrinkSelection", "Selection: Shrink Selection", "alt+shift+left", a.shrinkSelection},
		{"search.find", "Search: Find in File", "ctrl+f", func() { a.find(false) }},
		{"search.next", "Search: Next Match", "f3", func() { a.repeatFind(false) }},
		{"search.previous", "Search: Previous Match", "shift+f3", func() { a.repeatFind(true) }},
		{"search.replace", "Search: Replace in File", "ctrl+h", func() { a.find(true) }},
		{"search.workspace", "Search: Find in Workspace", "ctrl+shift+f", a.workspaceSearch},
		{"search.workspaceReplace", "Search: Replace in Workspace…", "", a.workspaceReplace},
		{"navigate.line", "Go to Line…", "ctrl+g", a.goLine},
		{"navigate.back", "Navigate: Jump Back", "alt+left", a.jumpBack},
		{"navigate.forward", "Navigate: Jump Forward", "alt+right", a.jumpForward},
		{"view.sidebar", "View: Toggle Sidebar", "ctrl+b", a.toggleSidebar},
		{"view.wordWrap", "View: Toggle Word Wrap", "alt+z", a.toggleWordWrap},
		{"view.inlineDiagnostics", "View: Toggle Inline Diagnostics", "", a.toggleInlineDiagnostics},
		{"view.fold", "View: Toggle Fold at Cursor", "ctrl+shift+[", a.toggleFold},
		{"view.unfoldAll", "View: Unfold All", "ctrl+shift+]", a.unfoldAll},
		{"view.zen", "View: Toggle Zen Mode", "ctrl+k z", a.toggleZenMode},
		{"view.theme", "Preferences: Color Theme…", "ctrl+k ctrl+t", a.chooseTheme},
		{"view.fontDisplay", "Preferences: Font Display…", "ctrl+k ctrl+f", a.chooseFontDisplay},
		{"view.explorer", "View: Explorer", "ctrl+shift+e", func() { a.showSidebar("Explorer") }},
		{"activity.explorer", "Activity: Toggle Explorer", "", func() { a.toggleSidebarView("Explorer") }},
		{"activity.search", "Activity: Toggle Search", "", func() { a.toggleSidebarView("Search") }},
		{"activity.git", "Activity: Toggle Source Control", "", func() { a.toggleSidebarView("Git") }},
		{"explorer.filter", "Explorer: Filter Files", "", a.focusTreeFilter},
		{"explorer.clearFilter", "Explorer: Clear Filter", "", func() { a.setTreeQuery(""); a.focus = "filter" }},
		{"explorer.refresh", "Explorer: Refresh", "", a.scanTree},
		{"view.split", "View: Toggle Split Editor", "ctrl+\\", a.splitEditor},
		{"view.splitRight", "View: Split Editor Right", "ctrl+k \\", func() { a.splitEditorAxis(splitHorizontal) }},
		{"view.splitDown", "View: Split Editor Down", "ctrl+k -", func() { a.splitEditorAxis(splitVertical) }},
		{"view.closePane", "View: Close Active Pane", "ctrl+k w", a.closeActivePane},
		{"view.closeOtherPanes", "View: Close Other Panes", "ctrl+k o", a.closeOtherPanes},
		{"view.other", "View: Focus Other Pane", "ctrl+k ctrl+o", func() { a.cycleVisiblePane(1); a.syncTerminalFocus() }},
		{"view.focusLeft", "View: Focus Pane Left", "ctrl+k left", func() { a.focusPaneDirection("left") }},
		{"view.focusRight", "View: Focus Pane Right", "ctrl+k right", func() { a.focusPaneDirection("right") }},
		{"view.focusUp", "View: Focus Pane Up", "ctrl+k up", func() { a.focusPaneDirection("up") }},
		{"view.focusDown", "View: Focus Pane Down", "ctrl+k down", func() { a.focusPaneDirection("down") }},
		{"view.swapPane", "View: Swap Pane", "ctrl+k s", a.swapActivePane},
		{"view.toggleSplitAxis", "View: Flip Split Orientation", "ctrl+k f", a.toggleSplitAxis},
		{"view.equalizeSplits", "View: Reset Split Sizes (Equalize)", "ctrl+k =", a.equalizeSplits},
		{"view.paneMaximize", "View: Toggle Maximize Active Pane", "ctrl+k m", a.toggleMaximizePane},
		{"view.moveTabNextPane", "View: Move Tab to Next Pane", "ctrl+k ctrl+m", a.moveActiveTabToNextPane},
		{"view.resizePaneWider", "View: Resize Pane Wider", "ctrl+k ]", func() { a.resizeActivePane(splitHorizontal, 0.05) }},
		{"view.resizePaneNarrower", "View: Resize Pane Narrower", "ctrl+k [", func() { a.resizeActivePane(splitHorizontal, -0.05) }},
		{"view.nextTab", "View: Next Tab", "ctrl+tab", func() { a.nextTab(1) }},
		{"view.previousTab", "View: Previous Tab", "ctrl+shift+tab", func() { a.nextTab(-1) }},
		{"view.panel", "View: Toggle Panel", "ctrl+j", func() {
			if a.panelVisible {
				a.hidePanelPanes()
			} else {
				a.showPanelPanes()
			}
		}},
		{"view.terminal", "View: Focus Terminal", "f4", a.toggleTerminal},
		{"view.showTerminal", "Terminal: Show Terminal", "", a.showTerminal},
		{"view.panelDock", "View: Toggle Panel Position (Bottom / Right)", "", func() {
			if a.panelDock == "right" {
				a.dockPanelTo("bottom")
			} else {
				a.dockPanelTo("right")
			}
		}},
		{"view.panelMaximize", "View: Toggle Maximize Panel", "", a.togglePanelMaximize},
		{"view.hidePanel", "View: Hide Bottom Panel", "", a.hidePanel},
		{"terminal.kill", "Terminal: Kill Shell Session", "", a.killTerminal},
		{"terminal.new", "Terminal: New Terminal", "", a.newTerminal},
		{"terminal.splitRight", "Terminal: Split Terminal Right", "", func() { a.splitTerminalPane(splitHorizontal) }},
		{"terminal.splitDown", "Terminal: Split Terminal Down", "", func() { a.splitTerminalPane(splitVertical) }},
		{"terminal.newInFileDir", "Terminal: New Terminal in Current File Folder", "", a.newTerminalInFileDir},
		{"terminal.restart", "Terminal: Restart Session", "", func() { a.restartTerminal(a.terminalActive) }},
		{"terminal.clear", "Terminal: Clear Buffer", "", a.clearTerminal},
		{"terminal.rename", "Terminal: Rename Session…", "", func() { a.renameTerminal(a.terminalActive) }},
		{"terminal.find", "Terminal: Find in Output…", "", a.openTerminalFind},
		{"terminal.copy", "Terminal: Copy Selection", "", a.copyTerminalCommand},
		{"terminal.copyScreen", "Terminal: Copy Visible Output", "", a.copyTerminalVisible},
		{"terminal.selectMode", "Terminal: Toggle Select / Copy Mode", "", a.toggleTerminalSelectMode},
		{"terminal.paste", "Terminal: Paste", "", func() {
			if a.term != nil && !a.termExited {
				a.focus = "terminal"
				a.readClipboard()
			}
		}},
		{"terminal.scrollToBottom", "Terminal: Scroll to Bottom", "", a.scrollTerminalToBottom},
		{"terminal.toggleShortcuts", "Terminal: Toggle SunBook Shortcuts", "", a.toggleTerminalShortcuts},
		{"terminal.switch", "Terminal: Switch Session…", "", a.chooseTerminal},
		{"terminal.next", "Terminal: Next Session", "", func() { a.nextTerminal(1) }},
		{"terminal.previous", "Terminal: Previous Session", "", func() { a.nextTerminal(-1) }},
		{"view.nextFocus", "View: Focus Next Panel", "f6", a.cycleFocus},
		{"view.problems", "View: Problems", "", func() {
			p := a.ensurePanelPane(paneProblems)
			if p == nil {
				return
			}
			a.setActivePane(p)
		}},
		{"view.git", "View: Source Control", "ctrl+shift+g", func() { a.showSidebar("Git") }},
		{"search.run", "Search: Run Workspace Search", "", a.startWorkspaceSearch},
		{"search.clear", "Search: Clear Workspace Search", "", a.clearWorkspaceSearch},
		{"search.stop", "Search: Stop Workspace Search", "", a.stopWorkspaceSearch},
		{"search.case", "Search: Toggle Match Case", "", func() { a.search.options.Case = !a.search.options.Case; a.rerunSearchOptions() }},
		{"search.word", "Search: Toggle Whole Word", "", func() { a.search.options.Word = !a.search.options.Word; a.rerunSearchOptions() }},
		{"search.regex", "Search: Toggle Regular Expression", "", func() { a.search.options.Regex = !a.search.options.Regex; a.rerunSearchOptions() }},
		{"search.paths", "Search: Include / Exclude Files", "", a.toggleSearchPaths},
		{"search.error", "Search: Show Error", "", func() { a.showText("Search Error", a.search.errMsg) }},
		{"language.complete", "Language: Trigger Completion", "ctrl+space", func() { a.requestCompletion(true) }},
		{"completion.settings", "Completion: Settings…", "", a.completionSettingsMenu},
		{"completion.toggleAuto", "Completion: Toggle Auto-Trigger", "", a.toggleAutoTriggerCompletion},
		{"completion.toggleLocalFallback", "Completion: Toggle Local Fallback", "", a.toggleLocalCompletionFallback},
		{"inlineCompletion.toggle", "Completion: Toggle Inline Ghost Text", "", a.toggleInlineCompletion},
		{"inlineCompletion.trigger", "Inline Completion: Trigger", "alt+\\", func() { a.triggerInlineCompletion(true) }},
		{"inlineCompletion.accept", "Inline Completion: Accept", "", func() { a.acceptInlineCompletion() }},
		{"inlineCompletion.acceptWord", "Inline Completion: Accept Next Word", "", func() { a.acceptInlineCompletionWord() }},
		{"inlineCompletion.next", "Inline Completion: Next Suggestion", "", func() { a.cycleInlineCompletion(1) }},
		{"inlineCompletion.prev", "Inline Completion: Previous Suggestion", "", func() { a.cycleInlineCompletion(-1) }},
		{"inlineCompletion.dismiss", "Inline Completion: Dismiss", "", a.clearInlineCompletion},
		{"language.hover", "Language: Hover", "alt+h", a.hover},
		{"language.signatureHelp", "Language: Signature Help", "alt+shift+h", a.signatureHelp},
		{"language.definition", "Language: Go to Definition", "f12", func() { a.definition(false) }},
		{"language.references", "Language: Find References", "shift+f12", func() { a.definition(true) }},
		{"language.implementation", "Language: Go to Implementation", "ctrl+k i", a.implementation},
		{"language.typeDefinition", "Language: Go to Type Definition", "ctrl+k t", a.typeDefinition},
		{"language.codeAction", "Language: Code Actions…", "alt+.", a.codeActions},
		{"language.symbols", "Language: Go to Symbol in File…", "ctrl+shift+o", a.documentSymbols},
		{"language.workspaceSymbols", "Language: Go to Symbol in Workspace…", "ctrl+t", a.workspaceSymbols},
		{"language.rename", "Language: Rename Symbol", "f2", a.renameSymbol},
		{"language.format", "Language: Format Document", "alt+shift+f", a.format},
		{"language.toggleInlayHints", "LSP: Toggle Inlay Hints", "", a.toggleInlayHints},
		{"language.restart", "Language: Restart Language Servers", "", a.restartLanguages},
		{"tools.manage", "Tools: Manage Language Servers & Tools…", "", a.openToolsManager},
		{"tools.extraPaths", "Tools: Configure Extra PATH Directories…", "", a.manageExtraPaths},
		{"tools.catalog", "Tools: Configure Install Catalog & Probe Options…", "", a.openToolCatalogOptions},
		{"tools.refresh", "Tools: Refresh Environment & Retry Missing Tools", "", a.refreshToolEnvironment},
		{"git.branches", "Git: Manage Branches…", "", a.branchManager},
		{"git.stash", "Git: Manage Stashes…", "", a.stashManager},
		{"git.refresh", "Git: Refresh", "", a.refreshGit},
		{"git.stage", "Git: Stage Selected File", "", func() { a.gitAction(true) }},
		{"git.unstage", "Git: Unstage Selected File", "", func() { a.gitAction(false) }},
		{"git.diff", "Git: Show Worktree Diff", "", func() { a.gitDiff(false) }},
		{"git.stagedDiff", "Git: Show Staged Diff", "", func() { a.gitDiff(true) }},
		{"git.selectedDiff", "Git: Show Selected Diff", "", a.selectedGitDiff},
		{"git.open", "Git: Open Selected File", "", a.openGitFile},
		{"git.commit", "Git: Commit Staged Changes…", "", a.commit},
		{"git.more", "Git: More Actions", "", a.gitMore},
		{"git.stageAll", "Git: Stage All Repository Changes", "", func() { a.gitAllAction(true) }},
		{"git.unstageAll", "Git: Unstage All Files", "", func() { a.gitAllAction(false) }},
		{"git.stageCHANGES", "Git: Stage Tracked Changes", "", func() { a.gitStageGroup("CHANGES") }},
		{"git.stageUNTRACKED", "Git: Stage Untracked Files", "", func() { a.gitStageGroup("UNTRACKED") }},
		{"git.stageCONFLICTS", "Git: Stage Resolved Conflicts", "", func() { a.gitStageGroup("CONFLICTS") }},
		{"git.toggleCHANGES", "Git: Expand / Collapse Changes", "", func() { a.toggleGitGroup("CHANGES") }},
		{"git.toggleUNTRACKED", "Git: Expand / Collapse Untracked", "", func() { a.toggleGitGroup("UNTRACKED") }},
		{"git.toggleSTAGED", "Git: Expand / Collapse Staged", "", func() { a.toggleGitGroup("STAGED") }},
		{"git.toggleCONFLICTS", "Git: Expand / Collapse Conflicts", "", func() { a.toggleGitGroup("CONFLICTS") }},
		{"git.history", "Git: Recent Commits", "", func() { a.gitHistory(false) }},
		{"git.fileHistory", "Git: Selected File History", "", func() { a.gitHistory(true) }},
		{"git.toggleLog", "Git: Expand / Restore Log", "", func() {
			a.gitLogExpanded = !a.gitLogExpanded
			if a.gitLogExpanded {
				a.focus = "gitLog"
			}
		}},
		{"git.nextChange", "Git: Next Change", "alt+]", func() { a.navigateGitChange(1) }},
		{"git.prevChange", "Git: Previous Change", "alt+[", func() { a.navigateGitChange(-1) }},
		{"git.blame", "Git: Toggle Inline Blame", "", a.toggleGitBlame},
		{"workspace.trust", "Workspace: Trust Current Folder…", "", a.trustCurrentFolder},
		{"workspace.readOnly", "Workspace: Toggle Read-Only Mode", "", a.toggleReadOnlyMode},
		{"workspace.trustedFolders", "Workspace: Manage Trusted Folders…", "", a.manageTrustedFolders},
		{"activity.remote", "Activity: Toggle Remote-SSH", "", func() { a.toggleSidebarView("Remote") }},
		{"remote.sidebar", "Remote-SSH: Show Remote Explorer", "ctrl+shift+r", func() { a.showSidebar("Remote") }},
		{"remote.menu", "Remote-SSH: Open Remote Menu…", "", a.remoteMenu},
		{"remote.connect", "Remote-SSH: Connect to Host…", "", a.remoteConnectPrompt},
		{"remote.refresh", "Remote-SSH: Refresh SSH Hosts", "", func() { a.reloadSSHHosts(); a.notify("Reloaded SSH hosts") }},
		{"remote.openConfig", "Remote-SSH: Open SSH Configuration File", "", a.openSSHConfig},
		{"remote.disconnect", "Remote-SSH: Close Remote Connection", "", a.disconnectRemote},
		{"remote.reconnect", "Remote-SSH: Reconnect", "", a.reconnectRemote},
		{"remote.log", "Remote-SSH: Show Connection Log", "", a.remoteShowLog},
		{"remote.killServer", "Remote-SSH: Kill Remote Server on Host…", "", a.remoteKillServerPrompt},
		{"remote.settings", "Remote-SSH: Settings…", "", a.remoteSettingsMenu},
		{"remote.downloadMode", "Remote-SSH: Server Download Strategy…", "", a.chooseRemoteDownloadStrategy},
		{"remote.ports", "Remote-SSH: Manage Forwarded Ports…", "", a.showPortsManager},
		{"remote.forwardPort", "Remote-SSH: Forward a Port…", "", a.promptForwardPort},
		{"remote.stopPort", "Remote-SSH: Stop Forwarded Port…", "", a.stopPortPrompt},
		{"remote.stopAllPorts", "Remote-SSH: Stop All Forwarded Ports", "", a.stopAllForwardedPorts},
		{"remote.refreshPorts", "Remote-SSH: Detect Remote Listening Ports", "", func() {
			if a.portManager() == nil {
				a.notify("Port detection requires an active Remote-SSH connection")
				return
			}
			a.refreshDetectedRemotePorts(false)
			a.notify("Detecting remote listening ports…")
		}},
		{"remote.toggleWatcher", "Remote-SSH: Toggle Remote File Watcher", "", a.toggleRemoteWatcher},
		{"activity.acp", "Activity: Toggle ACP Agent Panel", "", a.toggleACPPanel},
		{"acp.toggle", "ACP: Toggle Agent Panel", "ctrl+shift+a", a.toggleACPPanel},
		{"acp.chooseAgent", "ACP: Select / Connect Agent…", "", a.chooseACPAgent},
		{"acp.restart", "ACP: Restart / Reconnect Agent", "", a.restartACPSession},
		{"acp.newSession", "ACP: New Session", "", a.newACPSession},
		{"acp.cancel", "ACP: Cancel Current Turn", "", a.cancelACPTurn},
		{"acp.mode", "ACP: Switch Session Mode…", "", a.chooseACPMode},
		{"acp.configOption", "ACP: Session Options (Model / Effort / Config)…", "", a.chooseACPConfigOption},
		{"acp.authenticate", "ACP: Authenticate Agent…", "", a.authenticateACPAgent},
		{"acp.permission", "ACP: Show Pending Permission Request", "ctrl+k p", a.openACPPermissionOverlay},
		{"acp.resetApprovals", "ACP: Reset Session Approval Rules", "", a.resetACPApprovals},
		{"acp.logs", "ACP: View Agent Stderr Logs", "", a.showACPStderr},
		{"acp.maximize", "ACP: Toggle Maximize Agent Panel", "", a.toggleACPMaximize},
		{"acp.close", "ACP: Hide Agent Panel", "", a.closeACPPanel},
		{"agent.configureNative", "Agent: Configure Native Agent (Providers / Harness / Skills / MCP)…", "", a.configureNativeAgent},
		{"agent.chooseModel", "Agent: Select / Fetch Model…", "", a.chooseActiveNativeAgentModel},
		{"agent.chooseEffort", "Agent: Select Reasoning Effort…", "", func() { a.chooseNativeAgentEffortModal(false) }},
		{"agent.contextSettings", "Agent: Context Window & Auto-Compact…", "", a.openNativeAgentContextQuickMenu},
		{"agent.sessions", "Agent: Session History (Search, Preview, Resume, Fork)…", "", a.chooseNativeAgentSessions},
		{"agent.skills", "Agent: Manage Skills (Workspace & User)…", "", a.openAgentSkillsManager},
		{"agent.mcp", "Agent: Manage MCP Servers (Tools / Resources / Prompts)…", "", a.openAgentMCPManager},
		{"agent.toggleThoughts", "Agent: Toggle All Thinking Blocks", "", a.toggleAllACPThoughts},
		{"agent.copySelected", "Agent: Copy Selected Transcript Block", "", a.copySelectedACPBlock},
		{"agent.checkpoints", "Agent: Rewind to Checkpoint…", "", a.chooseNativeAgentCheckpoints},
		{"agent.compact", "Agent: Compact Conversation Context", "", a.compactNativeAgentContext},
		{"review.open", "Agent Review: Open Multi-File Diff Review", "ctrl+k r", a.openAgentReview},
		{"review.workspace", "Agent Review: Review All Workspace Changes", "", a.openWorkspaceChangesReview},
		{"review.snapshotBaseline", "Agent Review: Snapshot Pre-Edit Baseline", "", a.snapshotReviewBaseline},
		{"review.baseline", "Agent Review: Switch Diff Baseline (Turn / HEAD / INDEX)", "", a.reviewCycleBaseline},
		{"review.acceptHunk", "Agent Review: Accept Current Hunk", "", a.reviewAcceptCurrentHunk},
		{"review.rejectHunk", "Agent Review: Reject Current Hunk", "", a.reviewRejectCurrentHunk},
		{"review.acceptFile", "Agent Review: Accept Current File", "", a.reviewAcceptCurrentFile},
		{"review.rejectFile", "Agent Review: Reject Current File", "", a.reviewRejectCurrentFile},
		{"review.editHunk", "Agent Review: Edit Current Hunk In-Place", "", func() { a.enterReviewInlineEdit(-1) }},
		{"review.acceptAll", "Agent Review: Accept All Changes", "", a.reviewAcceptAll},
		{"review.rejectAll", "Agent Review: Reject All Changes", "", a.reviewRejectAll},
		{"review.toggleMode", "Agent Review: Toggle Unified / Side-by-Side", "", a.reviewToggleViewMode},
		{"review.close", "Agent Review: Close Review", "", a.closeAgentReview},
		{"view.toggleADE", "View: Toggle ADE Mode (IDE ↔ ADE)", "alt+shift+a", a.toggleADEMode},
		{"view.modeADE", "View: Switch to ADE Mode", "", a.enterADEMode},
		{"view.modeIDE", "View: Switch to IDE Mode", "", a.exitADEMode},
		{"ade.newLane", "ADE: New Agent Lane (Shared Workspace)", "", a.adeNewSharedLane},
		{"ade.closeLane", "ADE: Close Active Agent Lane", "", a.adeCloseActiveLane},
		{"ade.nextLane", "ADE: Next Agent Lane", "", func() { a.stepADELane(1) }},
		{"ade.prevLane", "ADE: Previous Agent Lane", "", func() { a.stepADELane(-1) }},
		{"ade.switchLane1", "ADE: Switch to Agent Lane 1", "alt+1", func() { a.adeSwitchLaneSlot(1) }},
		{"ade.switchLane2", "ADE: Switch to Agent Lane 2", "alt+2", func() { a.adeSwitchLaneSlot(2) }},
		{"ade.switchLane3", "ADE: Switch to Agent Lane 3", "alt+3", func() { a.adeSwitchLaneSlot(3) }},
		{"ade.switchLane4", "ADE: Switch to Agent Lane 4", "alt+4", func() { a.adeSwitchLaneSlot(4) }},
		{"ade.switchLane5", "ADE: Switch to Agent Lane 5", "alt+5", func() { a.adeSwitchLaneSlot(5) }},
		{"ade.switchLane6", "ADE: Switch to Agent Lane 6", "alt+6", func() { a.adeSwitchLaneSlot(6) }},
		{"ade.cycleLayout", "ADE: Cycle Multi-Lane Layout (Focused / Split / Grid)", "alt+shift+s", a.cycleADEMuxLayout},
		{"ade.toggleLaneZoom", "ADE: Toggle Maximize Active Lane", "", a.toggleADELaneZoom},
		{"ade.toggleStage", "ADE: Toggle Right Context Stage", "", a.toggleADEStage},
		{"ade.toggleStagePin", "ADE: Pin / Unpin Right Stage", "", a.toggleADEStagePin},
		{"ade.stageReview", "ADE: Show Review Stage", "ctrl+k 1", func() { a.adeCommandStage(adeStageReview) }},
		{"ade.stageCode", "ADE: Show Code Stage", "ctrl+k 2", func() { a.adeCommandStage(adeStageCode) }},
		{"ade.stageTerminal", "ADE: Show Terminal Stage", "ctrl+k 3", func() { a.adeCommandStage(adeStageTerminal) }},
		{"ade.stageOverview", "ADE: Show Overview Stage", "ctrl+k 4", func() { a.adeCommandStage(adeStageOverview) }},
		{"ade.reviewFilterLane", "ADE Review: Toggle Current Lane / All Lanes Filter", "", a.toggleReviewLaneFilter},
		{"activity.adeSessions", "Activity: Toggle ADE Sessions & Lanes", "", func() { a.toggleSidebarView("Sessions") }},
		{"ade.sessions", "ADE: Focus Sessions & Lanes Sidebar", "", func() { a.showSidebar("Sessions") }},
		{"ade.sessionsRefresh", "ADE: Refresh Saved Agent Sessions", "", func() { a.refreshADESessionsAsync(true); a.notify("Refreshing saved agent sessions…") }},
		{"ade.sessionsClearFilter", "ADE: Clear Sessions Filter", "", func() { a.setADESessionsFilter("") }},
		{"ade.newWorktreeLane", "ADE: New Worktree Agent Lane…", "", a.adeNewWorktreeLanePrompt},
		{"ade.manageWorktrees", "ADE: Manage Worktree Lanes…", "", a.adeManageWorktrees},
		{"ade.broadcast", "ADE: Broadcast Prompt to Multiple Lanes…", "", a.openADEBroadcastModal},
	}
	a.bindings = map[string]string{"f1": "app.commands", "ctrl+shift+z": "edit.redo", "f3": "search.find", "f5": "git.refresh", "ctrl+k a": "view.toggleADE"}
	for _, c := range a.commands {
		if c.Key != "" {
			a.bindings[c.Key] = c.ID
		}
	}
	for key, id := range a.cfg.Keybindings {
		a.bindings[strings.ToLower(key)] = id
	}
}
func (a *App) execute(id string) {
	if a.pluginPreview() != nil && id == "view.other" {
		if a.focus == "markdown" {
			a.focus = "editor"
		} else {
			a.focus = "markdown"
		}
		return
	}
	if a.comparing() {
		if id == "view.other" {
			a.comparison.Pane = 1 - a.comparison.Pane
			a.focus = "diff"
			return
		}
		if id == "file.close" {
			a.closeComparison()
			return
		}
		if comparisonReadOnlyCommand(id) {
			a.notify("Read-only comparison · press o to open the working file")
			return
		}
	}
	if a.activeEditorShowsSettings() && settingsBlockedDocumentCommand(id) {
		a.notify("Settings tab is active · switch to a file tab to edit or save documents")
		return
	}
	if a.readOnly && readOnlyBlockedCommand(id) {
		a.requireWritable()
		return
	}
	if a.isPreviewCommandBlocked(id) {
		a.requireEditorWritable()
		return
	}
	for _, cmd := range a.commands {
		if cmd.ID == id {
			a.dismissCompletion()
			if !strings.HasPrefix(id, "inlineCompletion.") {
				a.clearInlineCompletion()
			}
			a.hoverFloat = nil
			if id != "language.signatureHelp" && id != "language.hover" && id != "view.inlineDiagnostics" {
				a.clearSignatureHelp()
			}
			cmd.Run()
			a.reveal()
			return
		}
	}
	if strings.HasPrefix(id, "plugin.") {
		a.notify("Plugin command unavailable; open Plugins to enable or review it")
		return
	}
	a.notify("Unknown command: " + id)
}
func (a *App) palette() {
	mode := a.effectiveActivityIcons()
	maxIconW := 1
	for _, cmd := range a.commands {
		if icon := a.actionIconForMode(mode, cmd.ID, cmd.Label); icon != "" {
			maxIconW = max(maxIconW, text.Width(icon, 4))
		}
	}
	slot := maxIconW + 1
	if mode == "nerd" {
		slot = max(3, maxIconW+2)
	}
	var items []item
	for _, cmd := range a.commands {
		cmd := cmd
		icon := a.actionIconForMode(mode, cmd.ID, cmd.Label)
		items = append(items, item{
			Label:     cmd.Label,
			Icon:      icon,
			IconColor: a.actionIconColor(cmd.ID),
			IconSlot:  slot,
			Detail:    strings.Join(a.commandKeys(cmd.ID), " / "),
			Action:    func() { a.execute(cmd.ID) },
		})
	}
	a.setModal(&modal{Title: "Command Palette", InputEnabled: true, Filter: true, Items: items, Hint: "Type a command · Enter runs · Esc closes"})
}
func (a *App) commandKeys(id string) []string {
	var keys []string
	for key, bound := range a.bindings {
		if bound == id {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}
func (a *App) help() {
	var body strings.Builder
	body.WriteString("KEYBOARD SHORTCUTS\nCurrent keybindings, including your configured overrides.\n\n")
	for _, c := range a.commands {
		keys := a.commandKeys(c.ID)
		if len(keys) == 0 {
			continue
		}
		fmt.Fprintf(&body, "%-26s %s\n", strings.Join(keys, " / "), c.Label)
	}
	body.WriteString(`
EDITOR & MOUSE
Arrows / Home / End       Move cursor; Shift extends selection
Ctrl+Left / Right        Move by word
Click / drag             Place cursor / select text
Double / triple click    Select word / line
Alt+click                Add cursor
Mouse wheel              Scroll; drag borders to resize (2x click resets 50/50)
Content scrollbar        Click or drag the 1-col track (+ Overview Ruler markers)
Sticky Scroll header     Click pinned scope header to jump to its definition
Drag tab / pane header   Reorder, move across panes, swap, merge, or 4-way split
Drag terminal / Explorer Drop onto any pane edge or workspace edge to combine
Ctrl+K \ / Ctrl+K -      Split active editor Right / Down (nested splits)
Ctrl+K Arrows / Ctrl+O   Focus pane Left/Right/Up/Down or cycle panes
Ctrl+K F / S / = / M     Flip axis / Swap pane / Equalize / Maximize pane
Ctrl+K W / O / [ / ]     Close pane / Close others / Resize narrower or wider
Click preview tab        Unlock read-only preview for editing (italic = preview)

FIND, REPLACE & SNIPPETS
Ctrl+F / Ctrl+H          Floating Find / Find & Replace bar (Esc dismisses)
Enter / Shift+Enter      Next / previous match (or Replace one in Replace field)
Alt+C / W / R / L        Toggle Match Case / Whole Word / Regex / In Selection
Alt+Enter                Select all matches as multi-cursor
Alt+A / Ctrl+Alt+Enter   Replace all matches atomically (supports $1 / $0 / \n)
Tab / Shift+Tab (Snippet) Jump to next / previous LSP snippet tabstop (Esc exits)
↑ / ↓ + Enter (Choice)   Cycle & confirm LSP snippet choice placeholder
F12 / Shift+F12          Go to Definition / Find References
Ctrl+K I / Ctrl+K T      Go to Implementation / Go to Type Definition

OPEN / QUICK OPEN
Ctrl+L                   Edit folder path in Open
Enter / Go               Navigate the edited folder path
Open Folder / Alt+Enter  Open current folder as workspace (prompts trust if new)
Ctrl+Enter               Open selected folder as workspace / file in split
Alt+Up / Up button       Browse the parent folder
Tab                      Complete file / folder; leave path field
file:line:column         Jump when opening, e.g. main.go:20:5
Esc                      Cancel path edit, then close the picker

EXPLORER & SEARCH
Single click             Open file as a read-only preview
Click file again         Unlock the read-only preview for editing
/ or Ctrl+F (Explorer)   Focus the filename filter
Up / Down + Enter        Select and open a result
Delete (Explorer)        Delete selected file or folder, after confirmation
F2 (Explorer)            Rename selected file or folder
New / Ctrl+N             Create file in selected folder (Tab toggles folder)
Ctrl+Shift+N             Create new folder in selected folder / file's parent
Click workspace name     Use workspace root for new files
Esc (Explorer filter)    Clear the filter
Tab (Search results)     Return to search input
Click file heading       Expand / collapse search results
Aa / W / .* / ...        Search case / word / regex / file globs

SOURCE CONTROL
s / u                    Stage / unstage selected file
S / U                    Stage / unstage all files
Enter / d                View selected comparison
D                        View staged comparison
o                        Open working file for editing
c                        Focus commit message; Enter commits staged files
Ctrl+J (message)         Insert a newline; arrows navigate wrapped lines
Enter / Space (group)    Expand / collapse group; Left / Right folds / expands
/ or Ctrl+F              Filter changed paths
h / Tab                  Focus log / switch lists
Enter / click (log)      Expand commit files / folders; view file comparison
Left / Right (log)       Collapse / expand the selected tree node
d (log)                  View the full commit patch
b                        Manage local and remote branches
m                        More Git actions

PLUGINS
Ctrl+Shift+X             Open Plugins sidebar
Enter (Plugins sidebar)  Open plugin actions and commands
x / Space / 1-9          Run selected plugin command directly
e / c / R / l / d        Enable/disable, configure, restart, logs, remove
/ or Ctrl+F              Filter installed plugins
s / i / r                Browse Plugin Store / install local folder / refresh
Tab / Ctrl+D (Store)     Switch store filter tab / quick install or manage
Ctrl+G / Ctrl+R (Store)  Toggle gh-proxy / refresh GitHub catalog
a / s / v / c / g (Preview)  Format/Refresh, Sync scroll, Source/Read, Copy, Configure preview
Plugin edits             Preview before applying; Ctrl+Z undoes the transaction

REMOTE-SSH
Ctrl+Shift+R             Open Remote-SSH Explorer sidebar
Status bar >< badge      Open Remote-SSH menu / switch or close host
Enter / Space (Remote)   Connect to host / expand recent remote folders
n / r / e / k / l / d    New host, refresh, edit ~/.ssh/config, kill server, logs, disconnect

AI AGENT PANEL
Ctrl+Shift+A             Toggle AI Agent panel (focuses composer)
Enter / Ctrl+J           Send prompt / insert newline (Shift+Enter also inserts newline)
Up / Down (Composer)     Navigate wrapped lines or cycle prompt history
@ / / (Composer)         Attach files, @selection, @diagnostics, @skill:, @mcp: or run /commands
Shift+Tab (Composer)     Cycle Agent mode (Auto / Plan / Bypass)
Footer pills (Click)     Switch Mode (dropdown), Model (live API fetch), Effort (dropdown), or Context
Tab (Composer)           Move focus to transcript cards and scroll view
i (Transcript)           Return focus to prompt composer
Tab / Shift+Tab / n / p  Step through thinking, tool cards, or all transcript blocks
Enter / Space (Card)     Expand/collapse thinking or tool card; jump to file location / Diff Review
t / o / c / h / d / r    Toggle all thoughts / inspect tool output / copy block / history / review / restart
Esc                      Cancel active agent turn, or return focus to editor
Ctrl+K P / Ctrl+K R      Open pending permission prompt / multi-file Agent Diff Review

COMPARISON
Tab                      Switch comparison pane
Up / Down / wheel        Scroll both sides
Left / Right             Pan the focused pane
n / p                    Next / previous change
o                        Open working file for editing
Esc                      Close comparison

TERMINAL & DIALOGS
F4                       Open terminal / switch shell and editor focus
Ctrl+J                   Show / hide panel; keep all shells running
Terminal +               Create an independent shell session
Session number / name    Dropdown: ↑/↓ + Enter switch, d Kill, F2 Rename, n New
Right / Bottom / Max     Dock or maximize panel; drag divider to resize
Shift+PgUp / PgDn        Scroll terminal history; Shift+Home/End top/bottom
Drag / 2x / 3x click     Select chars / word / line (Shift or Select Mode bypasses app mouse)
Select / Select On       Copy Mode for mouse-reporting TUIs (pi, vim, tmux): drag or arrows+Space, Enter/y copy, Esc exit
Ctrl+Shift+C / V         Copy terminal selection (or enter Select Mode in app-mouse TUIs) / paste clipboard (or right-click)
Alt+M                    Toggle Content Copy Mode (bounded select & copy inside content boxes; TUI stays clickable)
Alt+C / n (Copy Mode)    Open Native Copy Sheet (borderless full-screen view with mouse off for browser select; Esc/Enter done, b back, w wrap)
Alt+Shift+M              Toggle global mouse capture (off = host terminal selects/copies; fallback without OSC 52)
Find / Alt+Click         Search scrollback output / open file:line:col in editor
Keys / Keys Off          Disable SunBook shortcuts in terminal so agent/shell keys pass through
Enter / R (exited)       Restart exited shell in-place; Kill closes session
Hide                     Hide terminal while keeping shell running
Kill                     Close current session; switch to another if available
Ordinary terminal keys   Sent to the shell, including Ctrl+C and Shift+Enter
Ctrl+U (input)           Clear input
New / Ctrl+N             Enter name (Tab or trailing / = folder; blank = Untitled)
Save an untitled file    Enter filename; Esc keeps the draft
Up / Down / Enter        Choose / accept a dialog item
Esc                      Close a dialog

BACKGROUND DAEMON
Ctrl+Q                   Choose Keep in background, Quit completely, or Cancel
Re-run sunbook           Reattaches to project daemon; subfolders reveal in Explorer
--list-daemons           List running background project daemons
--kill-daemon [dir]      Stop daemon (refuses unsaved edits; add --force to discard)

ONLINE UPDATE
Settings / F1            SunBook: Check for Updates… (syncs GitHub Releases)
Ctrl+D / Ctrl+G / Ctrl+R Update / toggle gh-proxy (auto fallback) / refresh
--check-update           Check latest GitHub Release from CLI (--gh-proxy optional)
--update                 Download, verify SHA-256, and atomically update (--stop-daemons optional)
--kill-all-daemons       Stop all daemons (add --force to discard unsaved edits)
--no-daemon              Run directly in the foreground without daemon mode
--no-session             Run standalone without restoring/saving or reusing daemons

All actions are available under More / the command palette.
Settings gear            Theme, file/button icons, plugins, word wrap and font display
`)
	a.showText("Keyboard Shortcuts", body.String())
	a.modal.Hint = "↑/↓ or wheel scrolls · PgUp/PgDn pages · ←/→ pans · Esc closes"
}
func (a *App) nextTab(dir int) {
	ed := a.activeEditorPane()
	docs := a.docs
	if ed != nil && len(ed.Tabs) > 0 {
		docs = ed.Tabs
	}
	if len(docs) == 0 {
		return
	}
	type cycleItem struct {
		doc     *editor.Document
		special string
	}
	items := make([]cycleItem, 0, len(docs)+2)
	for _, d := range docs {
		items = append(items, cycleItem{doc: d})
	}
	if a.comparison != nil {
		items = append(items, cycleItem{special: "diff"})
	}
	if ed != nil && a.settingsTabOpenInPane(ed.ID) {
		items = append(items, cycleItem{special: "settings"})
	}
	index := 0
	for i, it := range items {
		switch it.special {
		case "diff":
			if a.comparing() {
				index = i
			}
		case "settings":
			if a.settingsTabActiveInPane(ed) {
				index = i
			}
		default:
			if !a.comparing() && !a.settingsTabActiveInPane(ed) && it.doc == a.view().Doc {
				index = i
			}
		}
	}
	index = (index + dir + len(items)) % len(items)
	target := items[index]
	switch target.special {
	case "diff":
		a.comparison.Active = true
		a.focus = "diff"
	case "settings":
		a.activateSettingsTab()
	default:
		if ed != nil {
			a.activateDocInPane(ed, target.doc)
		} else {
			a.activate(target.doc)
		}
	}
}

func comparisonReadOnlyCommand(id string) bool {
	return strings.HasPrefix(id, "edit.") || strings.HasPrefix(id, "language.") || id == "file.save" || id == "file.saveAs" || id == "file.rename" || id == "file.delete" || id == "file.reload" || id == "search.find" || id == "search.replace" || id == "navigate.line"
}

// settingsBlockedDocumentCommand reports commands that mutate, save, or inspect
// the hidden code buffer behind an active Settings tab while allowing global
// preference toggles and workspace/tab/pane navigation commands.
func settingsBlockedDocumentCommand(id string) bool {
	switch id {
	case "edit.autoPairs", "language.toggleInlayHints", "language.restart", "language.workspaceSymbols", "inlineCompletion.toggle":
		return false
	}
	if comparisonReadOnlyCommand(id) {
		return true
	}
	if strings.HasPrefix(id, "inlineCompletion.") {
		return true
	}
	switch id {
	case "file.saveAll", "file.editPreview", "search.next", "search.previous",
		"view.fold", "view.unfoldAll", "git.nextChange", "git.prevChange":
		return true
	}
	return false
}
func (a *App) saveAll() {
	var next func(int)
	next = func(i int) {
		if i >= len(a.docs) {
			a.notify("All files saved")
			return
		}
		d := a.docs[i]
		if d.Dirty() {
			a.save(d, func() { next(i + 1) })
		} else {
			next(i + 1)
		}
	}
	next(0)
}

// Clipboard jobs start on the UI loop in submission order. Each job runs its
// blocking I/O in the background and finishes on the UI loop before the next
// job starts, including any OSC 52 fallback.
func (a *App) enqueueClipboardJob(start func()) {
	a.clipboardJobs = append(a.clipboardJobs, start)
	if len(a.clipboardJobs) == 1 {
		start()
	}
}

func (a *App) finishClipboardJob() {
	a.clipboardJobs[0] = nil
	a.clipboardJobs = a.clipboardJobs[1:]
	if len(a.clipboardJobs) > 0 {
		a.clipboardJobs[0]()
	}
}

type osc52Support uint8

const (
	osc52Unsupported osc52Support = iota
	osc52BestEffort               // live non-legacy TTY whose DA1 omitted capability 52
	osc52Confirmed                // screen.HasClipboard() == true (e.g. DA1 52)
)

func (a *App) osc52Capability() osc52Support {
	if a.screen == nil || a.isDetached() {
		return osc52Unsupported
	}
	if a.screen.HasClipboard() {
		return osc52Confirmed
	}
	if _, hasTTY := a.screen.Tty(); hasTTY && clipboard.SupportsOSC52(os.Getenv("TERM")) {
		return osc52BestEffort
	}
	return osc52Unsupported
}

func (a *App) osc52Multiplexer() clipboard.Multiplexer {
	if a.daemon != nil {
		// The attaching client already ran DetectMultiplexer (including its TERM
		// check) in its own environment; the daemon process env is not the
		// client's and must not be consulted here.
		return a.clientMultiplexer
	}
	return clipboard.DetectMultiplexer(os.Getenv)
}

func (a *App) emitOSC52(s string, support osc52Support) bool {
	if a.screen == nil || !clipboard.CanOSC52(s) {
		return false
	}
	if support == osc52Confirmed {
		a.screen.SetClipboard([]byte(s))
		return true
	}
	mux := a.osc52Multiplexer()
	switch mux {
	case clipboard.MultiplexerTmux:
		// Emit both standard OSC 52 (for tmux `set-clipboard on`) and tmux DCS
		// passthrough (for `set-clipboard external` + `allow-passthrough on`).
		a.screen.SetClipboard([]byte(s))
		if tty, ok := a.screen.Tty(); ok {
			if seq := clipboard.EncodeOSC52Passthrough(s, mux); seq != "" {
				_, _ = tty.Write([]byte(seq))
			}
		}
		return true
	case clipboard.MultiplexerScreen:
		// GNU screen drops raw OSC 52, so only chunked DCS passthrough can work.
		// Without a writable TTY there is nothing useful to send: report failure
		// instead of emitting a raw sequence screen would discard. A write error
		// may leave earlier chunks already sent; screen then holds an incomplete
		// OSC 52 that the terminal ignores, so failure is still the right result.
		tty, ok := a.screen.Tty()
		if !ok {
			return false
		}
		seq := clipboard.EncodeOSC52Passthrough(s, mux)
		if seq == "" {
			return false
		}
		_, err := tty.Write([]byte(seq))
		return err == nil
	default:
		a.screen.SetClipboard([]byte(s))
		return true
	}
}

func (a *App) osc52ClipboardNotice(cut bool, sent osc52Support) string {
	if sent == osc52BestEffort {
		prefix := "Sent to terminal clipboard (unconfirmed)"
		if cut {
			prefix = "Cut · sent to terminal clipboard (unconfirmed)"
		}
		if a.cfg.MouseCapture {
			return prefix + " · " + a.mouseCaptureToggleHint() + " for native copy"
		}
		return prefix
	}
	if cut {
		return "Cut (terminal clipboard)"
	}
	return "Copied (terminal clipboard)"
}

func (a *App) writeClipboard(s string, cut bool) {
	a.writeClipboardThen(s, cut, nil)
}

type clipboardWriteOutcome struct {
	SystemOK   bool
	OSC52Sent  osc52Support
	SSHSession bool
}

// clientConfirmed reports whether the write is confirmed to have reached the
// user's client clipboard. Inside an SSH session, remote host helpers such as
// pbcopy or xclip only write to the server side, so confirmation requires a
// DA1-confirmed OSC 52 delivery.
func (o clipboardWriteOutcome) clientConfirmed() bool {
	if o.OSC52Sent == osc52Confirmed {
		return true
	}
	return o.SystemOK && !o.SSHSession
}

// writeClipboardThen runs done on the UI loop once the clipboard write has
// finished, whichever path (system, OSC 52 or internal) it ended up using.
func (a *App) writeClipboardThen(s string, cut bool, done func()) {
	var wrapped func(clipboardWriteOutcome)
	if done != nil {
		wrapped = func(clipboardWriteOutcome) { done() }
	}
	a.writeClipboardWithOutcome(s, cut, wrapped)
}

// writeClipboardWithOutcome runs done on the UI loop once the clipboard write
// finishes, reporting the host helper result, OSC 52 delivery level, and
// whether the write ran inside an SSH session.
func (a *App) writeClipboardWithOutcome(s string, cut bool, done func(clipboardWriteOutcome)) {
	originGen := a.clientGen
	originScreen := a.screen
	sameTerminal := func() bool {
		return a.clientGen == originGen && a.screen == originScreen
	}
	a.enqueueClipboardJob(func() {
		a.clipboard.SetInternal(s)
		sshSession := clipboard.IsSSHSession()
		oscSent := osc52Unsupported
		oscAttempted := false
		if sameTerminal() {
			if support := a.osc52Capability(); support != osc52Unsupported && (sshSession || clipboard.PreferOSC52()) && clipboard.CanOSC52(s) {
				oscAttempted = true
				if a.emitOSC52(s, support) {
					oscSent = support
				}
			}
		}
		writeFn := a.clipboardWriteFn
		if writeFn == nil {
			writeFn = a.clipboard.Write
		}
		go func() {
			ok := writeFn(s)
			a.post(func() {
				defer a.finishClipboardJob()
				outcome := clipboardWriteOutcome{
					SystemOK:   ok,
					OSC52Sent:  oscSent,
					SSHSession: sshSession,
				}
				if done != nil {
					defer func() {
						done(outcome)
					}()
				}
				if !sameTerminal() {
					return
				}
				support := a.osc52Capability()
				if !ok && !oscAttempted && support != osc52Unsupported && clipboard.CanOSC52(s) && a.emitOSC52(s, support) {
					outcome.OSC52Sent = support
				}
				if sshSession {
					if outcome.OSC52Sent != osc52Unsupported {
						a.notify(a.osc52ClipboardNotice(cut, outcome.OSC52Sent))
						return
					}
					if len(s) > clipboard.MaxOSC52Bytes && support != osc52Unsupported {
						verb := "Copied"
						if cut {
							verb = "Cut"
						}
						a.notify(fmt.Sprintf("%s to internal clipboard (exceeds %d KiB terminal clipboard limit)", verb, clipboard.MaxOSC52Bytes/1024))
						return
					}
				}
				if ok {
					if !cut {
						a.notify("Copied")
					}
					return
				}
				if outcome.OSC52Sent != osc52Unsupported {
					a.notify(a.osc52ClipboardNotice(cut, outcome.OSC52Sent))
					return
				}
				if len(s) > clipboard.MaxOSC52Bytes && support != osc52Unsupported {
					verb := "Copied"
					if cut {
						verb = "Cut"
					}
					a.notify(fmt.Sprintf("%s to internal clipboard (exceeds %d KiB terminal clipboard limit)", verb, clipboard.MaxOSC52Bytes/1024))
					return
				}
				if cut {
					a.notify("Cut to internal clipboard")
				} else {
					a.notify("Copied to internal clipboard (system clipboard unavailable)")
				}
			})
		}()
	})
}
func (a *App) copy() {
	a.writeClipboard(a.view().SelectedText(), false)
}
func (a *App) cut() {
	if a.requireEditorWritable() {
		return
	}
	v := a.view()
	s := v.SelectedText()
	b := v.Doc.Buffer
	ranges := append([]text.Selection(nil), v.Selections...)
	for i, sel := range ranges {
		if sel.Empty() {
			r, _ := b.Position(sel.Head)
			lo, hi := b.LineStart(r), b.LineEnd(r)
			if hi < b.Len() {
				hi++
			}
			ranges[i] = text.Selection{Anchor: lo, Head: hi}
		}
	}
	if v.ReplaceRanges(ranges, "") {
		a.changed(v.Doc)
	}
	a.writeClipboard(s, true)
}
func (a *App) readClipboard() {
	// Clipboard commands are bounded but may block on a desktop service.
	m := a.modal
	v := a.view()
	version := v.Doc.Buffer.Version
	focus := a.focus
	editingOpenPath := false
	if s := m.openPicker(); s != nil {
		editingOpenPath = s.EditingPath
	}
	termTab := a.terminalActive
	termSess := a.term
	termFind := a.termFind
	termMenu := a.terminalMenu
	edFind := a.editorFind
	edFindField := findFieldNone
	if edFind != nil {
		edFindField = edFind.FocusedField
	}
	a.enqueueClipboardJob(func() {
		go func() {
			s, system := a.clipboard.Read()
			a.post(func() {
				defer a.finishClipboardJob()
				curEditingOpenPath := false
				if s := m.openPicker(); s != nil {
					curEditingOpenPath = s.EditingPath
				}
				curEdField := findFieldNone
				if a.editorFind != nil {
					curEdField = a.editorFind.FocusedField
				}
				if a.modal != m || a.focus != focus || a.termFind != termFind || a.terminalMenu != termMenu || a.editorFind != edFind || curEdField != edFindField || curEditingOpenPath != editingOpenPath {
					a.notify("Paste cancelled because focus or dialog changed")
					return
				}
				if focus == "terminal" && m == nil && termFind == nil {
					if a.terminalActive != termTab || a.term != termSess || termSess == nil || a.termExited {
						a.notify("Paste cancelled because target terminal changed")
						return
					}
				} else if a.view() != v || v.Doc.Buffer.Version != version {
					a.notify("Paste cancelled because focus or document changed")
					return
				}
				a.paste(s)
				if !system {
					a.notify("Pasted internal clipboard")
				}
			})
		}()
	})
}
func (a *App) paste(s string) {
	if s == "" || a.copySheet != nil {
		return
	}
	if a.terminalMenu != nil {
		return
	}
	if a.modal != nil {
		if a.modal.InputEnabled {
			a.modalInsert(strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", " "))
		}
		return
	}
	if a.termFind != nil {
		a.insertTerminalFind(s)
		return
	}
	if a.editorFind != nil && a.editorFind.FocusedField != findFieldNone && a.focus == "editor" {
		a.insertEditorFind(s)
		return
	}
	if a.focus == "terminal" {
		if a.term != nil && !a.termExited {
			a.clearTerminalSelection(a.terminalActive)
			if a.terminalActive != nil {
				a.terminalActive.selectMode = false
			}
			a.scrollTerminalToBottom()
			a.term.Paste(s)
		}
		return
	}
	if a.focus == "filter" {
		a.insertTreeQuery(s)
		return
	}
	if a.focus == "pluginFilter" {
		a.insertPluginFilter(s)
		return
	}
	if a.focus == "remoteFilter" {
		a.insertRemoteFilter(s)
		return
	}
	if a.focus == "adeSessionsFilter" {
		a.insertADESessionsFilter(s)
		return
	}
	if a.focus == "searchInclude" || a.focus == "searchExclude" {
		a.insertSearchPath(s)
		return
	}
	if a.focus == "searchInput" {
		a.insertSearchQuery(s)
		return
	}
	if a.focus == "gitMessage" || a.focus == "gitFilter" {
		a.insertGitInput(s)
		return
	}
	if a.focus == "acpInput" {
		a.acpInsertText(s)
		return
	}
	if a.focus == "agentReviewEdit" {
		a.reviewPasteText(s)
		return
	}
	if a.focus == "settingsSearch" {
		a.insertSettingsSearch(s)
		return
	}
	if a.activeEditorShowsSettings() {
		return
	}
	if a.comparing() {
		return
	}
	if a.focus == "editor" && a.requireEditorWritable() {
		return
	}
	if a.focus == "editor" && a.view().Insert(s) {
		a.changed(a.view().Doc)
		a.reveal()
	}
}
func (a *App) addCursor(dir int) {
	v := a.view()
	b := v.Doc.Buffer
	p := v.Head()
	r, c := b.Position(p)
	nr := r + dir
	if nr < 0 || nr >= b.LineCount() {
		return
	}
	p = b.LineStart(nr) + text.Offset(b.Line(nr), text.Column(b.Line(r), c, a.cfg.TabSize), a.cfg.TabSize)
	for _, s := range v.Selections {
		if s.Head == p {
			return
		}
	}
	v.Selections = append(v.Selections, text.Selection{Anchor: p, Head: p})
}
func (a *App) selectedRows() []int {
	set := map[int]bool{}
	b := a.view().Doc.Buffer
	for _, sel := range a.view().Selections {
		lo, hi := sel.Range()
		r, _ := b.Position(lo)
		z, _ := b.Position(hi)
		if hi > lo && hi == b.LineStart(z) {
			z--
		}
		for ; r <= z; r++ {
			set[r] = true
		}
	}
	rows := make([]int, 0, len(set))
	for r := range set {
		rows = append(rows, r)
	}
	sort.Ints(rows)
	return rows
}
func (a *App) indent(out bool) {
	v := a.view()
	b := v.Doc.Buffer
	var edits []text.Edit
	indentSize := a.docIndentSize(v.Doc)
	pad := "\t"
	if a.docInsertSpaces(v.Doc) {
		pad = strings.Repeat(" ", indentSize)
	}
	for _, row := range a.selectedRows() {
		start := b.LineStart(row)
		e := text.Edit{Start: start, End: start, Text: pad}
		if out {
			e.Text = ""
			s := b.Line(row)
			if strings.HasPrefix(s, "\t") {
				e.End++
			} else {
				for i := 0; i < min(indentSize, len(s)) && s[i] == ' '; i++ {
					e.End++
				}
			}
		}
		if e.Start != e.End || e.Text != "" {
			edits = append(edits, e)
		}
	}
	a.apply(edits)
}
func (a *App) toggleComment() {
	b := a.view().Doc.Buffer
	prefix := "//"
	if rl, ok := a.resolveLanguage(a.view().Doc.Path); ok && rl.CommentPrefix != "" {
		prefix = rl.CommentPrefix
	} else {
		key, _ := config.Language(a.view().Doc.Path)
		if key == "python" || filepath.Ext(a.view().Doc.Path) == ".sh" {
			prefix = "#"
		}
	}
	rows := a.selectedRows()
	all := true
	for _, r := range rows {
		line := strings.TrimLeft(b.Line(r), " \t")
		if line != "" && !strings.HasPrefix(line, prefix) {
			all = false
		}
	}
	var edits []text.Edit
	for _, r := range rows {
		s := b.Line(r)
		trimmed := strings.TrimLeft(s, " \t")
		if trimmed == "" {
			continue
		}
		at := b.LineStart(r) + len(s) - len(trimmed)
		e := text.Edit{Start: at, End: at, Text: prefix + " "}
		if all {
			e.Text = ""
			e.End += len(prefix)
			if len(trimmed) > len(prefix) && trimmed[len(prefix)] == ' ' {
				e.End++
			}
		}
		edits = append(edits, e)
	}
	a.apply(edits)
}
func (a *App) moveLines(dir int) {
	if a.requireEditorWritable() {
		return
	}
	v := a.view()
	b := v.Doc.Buffer
	rows := a.selectedRows()
	if len(rows) == 0 {
		return
	}
	first, last := rows[0], rows[len(rows)-1]
	if dir < 0 && first == 0 || dir > 0 && last == b.LineCount()-1 {
		return
	}
	var start, end int
	var replacement string
	if dir < 0 {
		start = b.LineStart(first - 1)
		end = b.LineEnd(last)
		replacement = b.Slice(b.LineStart(first), end) + "\n" + b.Line(first-1)
	} else {
		start = b.LineStart(first)
		end = b.LineEnd(last + 1)
		replacement = b.Line(last+1) + "\n" + b.Slice(start, b.LineEnd(last))
	}
	after := append([]text.Selection(nil), v.Selections...)
	shift := 0
	if dir < 0 {
		shift = -(len(b.Line(first-1)) + 1)
	} else {
		shift = len(b.Line(last+1)) + 1
	}
	for i := range after {
		after[i].Anchor += shift
		after[i].Head += shift
	}
	if b.Apply([]text.Edit{{Start: start, End: end, Text: replacement}}, v.Selections, after) {
		v.Selections = after
		a.changed(v.Doc)
	}
}
func (a *App) find(replace bool) {
	a.openEditorFind(replace)
}
func (a *App) findNext(needle string) bool {
	a.search.findQuery = needle
	found := a.selectFileMatch(needle, false, false) >= 0
	if !found && needle != "" {
		a.notify("No match")
	}
	return found
}
func (a *App) goLine() {
	a.prompt("Go to Line (line[:column])", "", func(s string) {
		origin, hasOrigin := a.currentJumpLocation()
		line, col := 1, 1
		_, _ = fmt.Sscanf(s, "%d:%d", &line, &col)
		b := a.view().Doc.Buffer
		r := max(0, min(line-1, b.LineCount()-1))
		a.view().Set(b.LineStart(r)+text.Offset(b.Line(r), max(0, col-1), a.cfg.TabSize), false)
		a.reveal()
		a.recordJumpFrom(origin, hasOrigin)
		a.scheduleDocHighlight()
	})
}
func (a *App) reload() {
	d := a.view().Doc
	if d.Path == "" {
		return
	}
	reload := func() {
		fresh, e := editor.OpenWith(a.workspace().FileStore(), d.Path)
		if e != nil {
			a.showError(e)
			return
		}
		version := d.Buffer.Version
		*d = *fresh
		d.Buffer.Version = version + 1
		a.reloadedDocument(d)
	}
	if d.Dirty() {
		a.choose("Discard changes and reload?", []item{{Label: "Reload", Action: reload}, {Label: "Cancel"}})
	} else {
		reload()
	}
}
func (a *App) renameFile() {
	if a.requireWritable() {
		return
	}
	d := a.view().Doc
	if d.Path == "" {
		a.saveAs(d, nil)
		return
	}
	a.prompt("Rename File", d.Path, func(path string) {
		if !a.pathIsAbs(path) {
			path = a.pathJoin(a.root, path)
		}
		path = a.pathClean(path)
		if path == d.Path {
			return
		}
		ws := a.workspace()
		if _, e := ws.Lstat(a.ctx, path); !os.IsNotExist(e) {
			a.notify("Destination already exists or cannot be accessed")
			return
		}
		for _, other := range a.docs {
			if other != d && other.Path == path {
				a.notify("Destination is already open")
				return
			}
		}
		func() {
			old := d.Path
			if e := ws.Rename(a.ctx, old, path, nil); e != nil {
				a.showError(e)
				return
			}
			a.closeDocLSPBindings(d, old)
			a.clearDocDiagnostics(d, a.lspURI(old))
			a.clearInlayHints(d)
			d.Path = path
			delete(a.highlightPending, d)
			a.scheduleHighlight(d)
			a.startLanguage(d)
			a.scanTree()
			a.refreshGit()
		}()
	})
}
func (a *App) restartLanguages() {
	a.stopAllLanguageServers()
	for _, d := range a.docs {
		a.startLanguage(d)
	}
	a.notify("Restarting language servers")
}
