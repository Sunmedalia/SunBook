package ui

import "github.com/gdamore/tcell/v3"

type modalKind uint8

const (
	modalKindGeneric modalKind = iota
	modalKindOpenPicker
	modalKindPickerPreview
	modalKindPluginStore
	modalKindAppUpdate
	modalKindFontPreview
	modalKindIconPreview
	modalKindThemePreview
	modalKindFindInFile
	modalKindSettings
	modalKindPluginCommands
	modalKindDiffViewer
	modalKindRemoteConnect
	modalKindRemotePorts
	modalKindExitPrompt
	modalKindAgentHistory
	modalKindAgentConfig
)

func (k modalKind) isSettingsFamily() bool {
	switch k {
	case modalKindSettings, modalKindAppUpdate, modalKindThemePreview,
		modalKindIconPreview, modalKindFontPreview, modalKindAgentConfig:
		return true
	}
	return false
}

type modalLayout struct {
	Box       rect
	LeftW     int
	RightRect rect
}

// ModalContent abstracts specialized modal layout, rendering, event handling,
// and lifecycle hooks out of the generic modal shell.
type ModalContent interface {
	Kind() modalKind
	ResetFrameGeometry()
	Layout(a *App, m *modal, screenW, screenH int) modalLayout
	SuppressInlineBody(a *App, m *modal, layout modalLayout) bool
	SubtitleOverride(a *App, m *modal) (text string, tail bool, hide bool, ok bool)
	InputFocused() bool
	RenderHeader(a *App, m *modal, box rect, contentY, leftTextW int, border tcell.Style) int
	SelectionStyle(a *App, m *modal, row rect) (tcell.Style, bool)
	FormatRowDetail(a *App, m *modal, it item, split bool, rowStyle tcell.Style) (string, tcell.Style, bool)
	RenderRowPrefix(a *App, m *modal, it item, x, y, maxW int, style tcell.Style) int
	EmptyText(m *modal) (string, bool)
	RenderRightPane(a *App, m *modal, area rect)
	HandleKey(a *App, m *modal, e *tcell.EventKey, name string) bool
	HandleMouse(a *App, m *modal, x, y int, fresh bool, wheel int) bool
	FilterItems(a *App, m *modal) bool
	InsertText(a *App, m *modal, s string) bool
	OnListClick(a *App, m *modal, idx int)
	OnSelectionChanged(a *App, m *modal, changed bool)
	ScrollSecondary(a *App, m *modal, delta int) bool
	OnClose(a *App, m *modal, accepted bool)
}

// baseModalContent provides default no-op implementations of ModalContent so
// concrete modals only override the hooks they specialize.
type baseModalContent struct {
	kind modalKind
}

func (b baseModalContent) Kind() modalKind                                 { return b.kind }
func (baseModalContent) ResetFrameGeometry()                               {}
func (baseModalContent) Layout(*App, *modal, int, int) modalLayout         { return modalLayout{} }
func (baseModalContent) SuppressInlineBody(*App, *modal, modalLayout) bool { return false }
func (baseModalContent) SubtitleOverride(*App, *modal) (string, bool, bool, bool) {
	return "", false, false, false
}
func (baseModalContent) InputFocused() bool { return true }
func (baseModalContent) RenderHeader(_ *App, _ *modal, _ rect, contentY, _ int, _ tcell.Style) int {
	return contentY
}
func (baseModalContent) SelectionStyle(*App, *modal, rect) (tcell.Style, bool) {
	return tcell.StyleDefault, false
}
func (baseModalContent) FormatRowDetail(*App, *modal, item, bool, tcell.Style) (string, tcell.Style, bool) {
	return "", tcell.StyleDefault, false
}
func (baseModalContent) RenderRowPrefix(*App, *modal, item, int, int, int, tcell.Style) int {
	return 0
}
func (baseModalContent) EmptyText(*modal) (string, bool)                      { return "", false }
func (baseModalContent) RenderRightPane(*App, *modal, rect)                   {}
func (baseModalContent) HandleKey(*App, *modal, *tcell.EventKey, string) bool { return false }
func (baseModalContent) HandleMouse(*App, *modal, int, int, bool, int) bool   { return false }
func (baseModalContent) FilterItems(*App, *modal) bool                        { return false }
func (baseModalContent) InsertText(*App, *modal, string) bool                 { return false }
func (baseModalContent) OnListClick(*App, *modal, int)                        {}
func (baseModalContent) OnSelectionChanged(*App, *modal, bool)                {}
func (baseModalContent) ScrollSecondary(*App, *modal, int) bool               { return false }
func (baseModalContent) OnClose(*App, *modal, bool)                           {}

func modalKindOf(m *modal) modalKind {
	if m == nil {
		return modalKindGeneric
	}
	if m.Content != nil {
		if k := m.Content.Kind(); k != modalKindGeneric {
			return k
		}
	}
	if m.Kind != modalKindGeneric {
		return m.Kind
	}
	return modalKindGeneric
}

func modalContentAs[T ModalContent](m *modal) (T, bool) {
	var zero T
	if m == nil || m.Content == nil {
		return zero, false
	}
	v, ok := m.Content.(T)
	return v, ok
}

func (m *modal) fontPreview() *fontDisplayPreview {
	p, _ := modalContentAs[*fontDisplayPreview](m)
	return p
}

func (m *modal) iconPreview() *iconPreview {
	p, _ := modalContentAs[*iconPreview](m)
	return p
}

func (m *modal) themePreview() *themePreview {
	p, _ := modalContentAs[*themePreview](m)
	return p
}

func (m *modal) appUpdate() *appUpdateModal {
	u, _ := modalContentAs[*appUpdateModal](m)
	return u
}

func (m *modal) pluginStore() *pluginStoreModal {
	s, _ := modalContentAs[*pluginStoreModal](m)
	return s
}

func (m *modal) agentHistory() *agentHistoryModal {
	h, _ := modalContentAs[*agentHistoryModal](m)
	return h
}

func (m *modal) agentConfig() *agentConfigModal {
	c, _ := modalContentAs[*agentConfigModal](m)
	return c
}

func (m *modal) openPicker() *openPicker {
	o, _ := modalContentAs[*openPicker](m)
	return o
}

func (m *modal) pickerPreview() *pickerPreview {
	if p, ok := modalContentAs[*pickerPreview](m); ok {
		return p
	}
	if o := m.openPicker(); o != nil {
		return o.Preview
	}
	return nil
}

// computeSplitModalLayout computes the standard centered wide modal frame and
// left/right split rects shared by preview/store/updater modals.
func computeSplitModalLayout(screenW, screenH, minLeftW, leftPct, heightMargin int) modalLayout {
	width := max(1, min(124, screenW-4))
	height := min(screenH-2, max(20, min(28, screenH-heightMargin)))
	if height < 3 {
		height = screenH
	}
	x := (screenW - width) / 2
	y := max(1, (screenH-height)/3)
	leftW := max(minLeftW, (width*leftPct)/100)
	return modalLayout{
		Box:       rect{X: x, Y: y, W: width, H: height},
		LeftW:     leftW,
		RightRect: rect{X: x + leftW + 1, Y: y + 1, W: max(0, width-leftW-2), H: max(0, height-3)},
	}
}

// closeModal closes the active modal through a single lifecycle path. When
// accepted is false, any pending Cancel callback is invoked.
func (a *App) closeModal(accepted bool) {
	m := a.modal
	a.modal = nil
	if m == nil {
		return
	}
	if m.Content != nil {
		m.Content.OnClose(a, m, accepted)
	}
	if !accepted && m.Cancel != nil {
		fn := m.Cancel
		m.Cancel = nil
		fn()
	}
	if a.settingsTabOpen() {
		a.refreshSettingsTab()
	}
}

// dismissModal closes the active modal as cancelled and invokes its Cancel hook if present.
func (a *App) dismissModal() {
	a.closeModal(false)
}
