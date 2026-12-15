package tui

// Profiles tab: list, connect, edit, delete saved connection profiles
// ([[profile]], §9.3 D8). It follows the SettingsModel shape — a selectable
// list plus a details pane and an edit form — and writes config.toml through
// cfg.Save() + dc.NotifySettingsChanged() exactly as Settings does.
//
// Only the pure helpers (renderList, validateProfileName, applyDelete) are
// unit-tested; the interactive form navigation is verified manually.

import (
	"errors"
	"fmt"
	"strings"

	"github.com/YourDoritos/pvpn/internal/api"
	"github.com/YourDoritos/pvpn/internal/config"
	"github.com/YourDoritos/pvpn/internal/i18n"
	"github.com/YourDoritos/pvpn/internal/ipc"
	"github.com/YourDoritos/pvpn/internal/profile"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// profileLabelWidth is the details/form label column width.
const profileLabelWidth = 18

// profilesMode is which pane the tab shows.
type profilesMode int

const (
	profilesList profilesMode = iota
	profilesForm
)

// profileField indexes the editable fields in the add/edit form, in display
// order.
type profileField int

const (
	fieldName profileField = iota
	fieldTarget
	fieldFilters
	fieldMode
	fieldProtocol
	fieldNetshield
	fieldPortFwd
	fieldKillswitch
	profileFieldCount
)

// validFormFilters mirrors config.validProfileFilters (unexported there) so
// the form can reject an unknown filter before writing a profile the loader
// would skip on the next read.
var validFormFilters = map[string]bool{"p2p": true, "secure_core": true, "tor": true, "streaming": true}

type ProfilesModel struct {
	width, height int

	cfg     *config.Config
	servers []api.LogicalServer
	tier    int

	cursor    int
	needsPaid []bool // parallel to cfg.Profiles; true when it only matches paid servers

	mode          profilesMode
	confirmDelete bool

	// Edit form state. editIdx is -1 for a new profile.
	editIdx     int
	formField   profileField
	fName       string
	fTarget     string
	fFilters    string
	fMode       string // "", "tunnel", "proxy"
	fProtocol   string // "", "smart", "wireguard", "stealth"
	fNetshield  *int
	fPortFwd    *bool
	fKillswitch *bool
	formErr     string

	// save is injectable for tests; defaults to cfg.Save.
	save func() error
}

func NewProfilesModel(cfg *config.Config) ProfilesModel {
	m := ProfilesModel{cfg: cfg, mode: profilesList, editIdx: -1}
	if cfg != nil {
		m.save = cfg.Save
	}
	m.recomputeNeedsPaid()
	return m
}

func (m *ProfilesModel) SetSize(w, h int) { m.width = w; m.height = h }

// SetServerList feeds the daemon's server list (and the user's tier) so the
// list can mark profiles that resolve only to servers above the user's plan.
// Without a list, nothing is marked (the resolver check is simply omitted).
func (m *ProfilesModel) SetServerList(servers []api.LogicalServer, tier int) {
	m.servers = servers
	m.tier = tier
	m.recomputeNeedsPaid()
}

// InputFocused reports whether the tab is in a state where the global
// 1/2/3/4 tab shortcuts in app.go must not steal key presses: while the edit
// form is open (profile names like "US#1" contain digits) or a delete is
// awaiting confirmation.
func (m ProfilesModel) InputFocused() bool {
	return m.mode == profilesForm || m.confirmDelete
}

func (m *ProfilesModel) recomputeNeedsPaid() {
	if m.cfg == nil {
		m.needsPaid = nil
		return
	}
	m.needsPaid = make([]bool, len(m.cfg.Profiles))
	if len(m.servers) == 0 {
		return
	}
	for i, p := range m.cfg.Profiles {
		if _, err := profile.Resolve(m.servers, p, m.tier); err != nil && errors.Is(err, profile.ErrNeedsPaid) {
			m.needsPaid[i] = true
		}
	}
}

// --- pure helpers (unit-tested) ---

// validateProfileName enforces a non-empty, case-insensitively unique name.
// excludeIdx skips one existing profile (the one being edited). It returns a
// short reason and false when the name is rejected.
func validateProfileName(profiles []config.ProfileConfig, name string, excludeIdx int) (string, bool) {
	if strings.TrimSpace(name) == "" {
		return "name is required", false
	}
	for i, p := range profiles {
		if i == excludeIdx {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(p.Name), strings.TrimSpace(name)) {
			return "a profile with that name already exists", false
		}
	}
	return "", true
}

// applyDelete returns profiles without the element at idx, preserving order.
// An out-of-range idx is a no-op.
func applyDelete(profiles []config.ProfileConfig, idx int) []config.ProfileConfig {
	if idx < 0 || idx >= len(profiles) {
		return profiles
	}
	out := make([]config.ProfileConfig, 0, len(profiles)-1)
	out = append(out, profiles[:idx]...)
	out = append(out, profiles[idx+1:]...)
	return out
}

// parseFilters splits a comma/space separated filter string, lower-casing and
// de-duplicating entries while preserving order.
func parseFilters(s string) []string {
	s = strings.ReplaceAll(s, ",", " ")
	seen := map[string]bool{}
	var out []string
	for _, f := range strings.Fields(s) {
		f = strings.ToLower(f)
		if seen[f] {
			continue
		}
		seen[f] = true
		out = append(out, f)
	}
	return out
}

// --- Update ---

func (m ProfilesModel) Update(msg tea.Msg, dc *ipc.Client) (ProfilesModel, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		if m.mode == profilesForm {
			return m.updateForm(msg, dc)
		}
		return m.updateList(msg, dc)
	}
	return m, nil
}

func (m ProfilesModel) updateList(msg tea.KeyMsg, dc *ipc.Client) (ProfilesModel, tea.Cmd) {
	if m.cfg == nil {
		return m, nil
	}
	if m.confirmDelete {
		switch msg.String() {
		case "y", "Y":
			m.cfg.Profiles = applyDelete(m.cfg.Profiles, m.cursor)
			if m.cursor >= len(m.cfg.Profiles) && m.cursor > 0 {
				m.cursor--
			}
			m.persist(dc)
			m.confirmDelete = false
		case "n", "N", "esc", "escape":
			m.confirmDelete = false
		}
		return m, nil
	}

	switch msg.String() {
	case "up", "k":
		if m.cursor > 0 {
			m.cursor--
		}
	case "down", "j":
		if m.cursor < len(m.cfg.Profiles)-1 {
			m.cursor++
		}
	case "enter":
		if m.cursor >= 0 && m.cursor < len(m.cfg.Profiles) {
			return m, connectProfileCmd(dc, m.cfg.Profiles[m.cursor].Name)
		}
	case "e":
		m.openEdit()
	case "n":
		m.openNew()
	case "d":
		if len(m.cfg.Profiles) > 0 {
			m.confirmDelete = true
		}
	}
	return m, nil
}

func (m ProfilesModel) updateForm(msg tea.KeyMsg, dc *ipc.Client) (ProfilesModel, tea.Cmd) {
	switch msg.String() {
	case "esc", "escape":
		m.mode = profilesList
		m.formErr = ""
		return m, nil
	case "up":
		if m.formField > 0 {
			m.formField--
		}
		return m, nil
	case "down", "tab":
		if m.formField < profileFieldCount-1 {
			m.formField++
		}
		return m, nil
	case "enter":
		return m.submitForm(dc)
	case "left":
		m.cycleField(-1)
		return m, nil
	case "right":
		m.cycleField(1)
		return m, nil
	case "backspace":
		m.editText(func(s string) string {
			if len(s) > 0 {
				return s[:len(s)-1]
			}
			return s
		})
		return m, nil
	default:
		if s := msg.String(); len(s) == 1 {
			m.editText(func(x string) string { return x + s })
		}
		return m, nil
	}
}

// persist writes cfg to disk and notifies the daemon so live settings take
// effect, matching the Settings tab's save path.
func (m *ProfilesModel) persist(dc *ipc.Client) {
	if m.save != nil {
		_ = m.save()
	}
	if dc != nil {
		go dc.NotifySettingsChanged()
	}
	m.recomputeNeedsPaid()
}

func (m *ProfilesModel) openNew() {
	m.mode = profilesForm
	m.editIdx = -1
	m.formField = fieldName
	m.fName, m.fTarget, m.fFilters = "", "fastest", ""
	m.fMode, m.fProtocol = "", ""
	m.fNetshield, m.fPortFwd, m.fKillswitch = nil, nil, nil
	m.formErr = ""
}

func (m *ProfilesModel) openEdit() {
	if m.cfg == nil || m.cursor < 0 || m.cursor >= len(m.cfg.Profiles) {
		return
	}
	p := m.cfg.Profiles[m.cursor]
	m.mode = profilesForm
	m.editIdx = m.cursor
	m.formField = fieldName
	m.fName, m.fTarget = p.Name, p.Target
	m.fFilters = strings.Join(p.Filters, " ")
	m.fMode, m.fProtocol = p.Mode, p.Protocol
	m.fNetshield = cloneInt(p.Netshield)
	m.fPortFwd = cloneBool(p.PortForwarding)
	m.fKillswitch = cloneBool(p.Killswitch)
	m.formErr = ""
}

func (m ProfilesModel) submitForm(dc *ipc.Client) (ProfilesModel, tea.Cmd) {
	if m.cfg == nil {
		m.mode = profilesList
		return m, nil
	}
	name := strings.TrimSpace(m.fName)
	if reason, ok := validateProfileName(m.cfg.Profiles, name, m.editIdx); !ok {
		m.formErr = reason
		return m, nil
	}
	target := strings.TrimSpace(m.fTarget)
	if target == "" {
		m.formErr = "target is required"
		return m, nil
	}
	filters := parseFilters(m.fFilters)
	for _, f := range filters {
		if !validFormFilters[f] {
			m.formErr = "unknown filter: " + f
			return m, nil
		}
	}

	p := config.ProfileConfig{
		Name:           name,
		Target:         target,
		Filters:        filters,
		Mode:           m.fMode,
		Protocol:       m.fProtocol,
		Netshield:      cloneInt(m.fNetshield),
		PortForwarding: cloneBool(m.fPortFwd),
		Killswitch:     cloneBool(m.fKillswitch),
	}
	if m.editIdx >= 0 && m.editIdx < len(m.cfg.Profiles) {
		m.cfg.Profiles[m.editIdx] = p
		m.cursor = m.editIdx
	} else {
		m.cfg.Profiles = append(m.cfg.Profiles, p)
		m.cursor = len(m.cfg.Profiles) - 1
	}
	m.persist(dc)
	m.mode = profilesList
	m.formErr = ""
	return m, nil
}

func (m *ProfilesModel) editText(f func(string) string) {
	switch m.formField {
	case fieldName:
		m.fName = f(m.fName)
	case fieldTarget:
		m.fTarget = f(m.fTarget)
	case fieldFilters:
		m.fFilters = f(m.fFilters)
	}
}

func (m *ProfilesModel) cycleField(dir int) {
	switch m.formField {
	case fieldMode:
		m.fMode = cycleStr(m.fMode, []string{"", "tunnel", "proxy"}, dir)
	case fieldProtocol:
		m.fProtocol = cycleStr(m.fProtocol, []string{"", "smart", "wireguard", "stealth"}, dir)
	case fieldNetshield:
		m.fNetshield = cycleNetshield(m.fNetshield, dir)
	case fieldPortFwd:
		m.fPortFwd = cycleBool3(m.fPortFwd, dir)
	case fieldKillswitch:
		m.fKillswitch = cycleBool3(m.fKillswitch, dir)
	}
}

// connectProfileCmd asks the daemon to connect by profile name. The resolved
// server/overrides are the daemon's job (§9.3); state changes arrive via
// events. A nil client (standalone mode) is a no-op.
func connectProfileCmd(dc *ipc.Client, name string) tea.Cmd {
	return func() tea.Msg {
		if dc == nil {
			return nil
		}
		if err := dc.Connect("", "", "", name); err != nil {
			return connectErrorMsg{Err: err}
		}
		return nil
	}
}

// --- View ---

func (m ProfilesModel) View() string {
	if m.mode == profilesForm {
		return m.boxed(m.viewForm())
	}

	title := StyleTitle.Render(i18n.T("settings.profiles_title"))
	parts := []string{title, "", m.renderList()}
	if details := m.renderDetails(); details != "" {
		parts = append(parts, "", details)
	}

	var statusLine string
	if m.confirmDelete && m.cfg != nil && m.cursor < len(m.cfg.Profiles) {
		statusLine = StyleWarning.Render(fmt.Sprintf("Delete %q? [y/n]", m.cfg.Profiles[m.cursor].Name))
	}
	parts = append(parts, "", statusLine, StyleHelp.Render(i18n.T("settings.profiles_help")))

	return m.boxed(lipgloss.JoinVertical(lipgloss.Left, parts...))
}

func (m ProfilesModel) boxed(content string) string {
	box := StyleBox.Width(70).Render(content)
	return lipgloss.Place(m.width, m.height-1, lipgloss.Center, lipgloss.Center, box)
}

func (m ProfilesModel) renderList() string {
	var rows []string
	if m.cfg == nil || len(m.cfg.Profiles) == 0 {
		rows = append(rows, StyleDim.Render(i18n.T("settings.profiles_empty")))
	} else {
		for i, p := range m.cfg.Profiles {
			line := fmt.Sprintf("%-20s %s", p.Name, StyleDim.Render(p.Target))
			if i < len(m.needsPaid) && m.needsPaid[i] {
				line += "  " + StyleWarning.Render(i18n.T("settings.profile_needs_paid"))
			}
			if i == m.cursor {
				rows = append(rows, StyleSelected.Render("> "+line))
			} else {
				rows = append(rows, StyleNormal.Render("  "+line))
			}
		}
	}
	if m.cfg != nil {
		for _, w := range m.cfg.ProfileWarnings {
			rows = append(rows, StyleError.Render(i18n.T("settings.profiles_warning", w.Profile, w.Key, w.Reason)))
		}
	}
	return lipgloss.JoinVertical(lipgloss.Left, rows...)
}

func (m ProfilesModel) renderDetails() string {
	if m.cfg == nil || m.cursor < 0 || m.cursor >= len(m.cfg.Profiles) {
		return ""
	}
	p := m.cfg.Profiles[m.cursor]
	row := func(labelKey, val string) string {
		return padLabel(i18n.T(labelKey), profileLabelWidth) + "  " + StyleValue.Render(val)
	}
	lines := []string{
		row("settings.profile_target", p.Target),
		row("settings.profile_filters", filtersLabel(p.Filters)),
		row("settings.profile_mode", inheritOr(p.Mode)),
		row("settings.profile_protocol", inheritOr(p.Protocol)),
		row("settings.profile_netshield", inheritOrInt(p.Netshield)),
		row("settings.profile_pf", inheritOrBool(p.PortForwarding)),
		row("settings.profile_ks", inheritOrBool(p.Killswitch)),
	}
	return lipgloss.JoinVertical(lipgloss.Left, lines...)
}

func (m ProfilesModel) viewForm() string {
	title := StyleTitle.Render(i18n.T("settings.profiles_title"))

	fields := []struct {
		field    profileField
		labelKey string
		val      string
	}{
		{fieldName, "settings.profile_name", m.fName},
		{fieldTarget, "settings.profile_target", m.fTarget},
		{fieldFilters, "settings.profile_filters", filtersDisplay(m.fFilters)},
		{fieldMode, "settings.profile_mode", inheritOr(m.fMode)},
		{fieldProtocol, "settings.profile_protocol", inheritOr(m.fProtocol)},
		{fieldNetshield, "settings.profile_netshield", inheritOrInt(m.fNetshield)},
		{fieldPortFwd, "settings.profile_pf", inheritOrBool(m.fPortFwd)},
		{fieldKillswitch, "settings.profile_ks", inheritOrBool(m.fKillswitch)},
	}

	var rows []string
	for _, f := range fields {
		val := f.val
		if m.formField == f.field && isTextField(f.field) {
			val += lipgloss.NewStyle().Foreground(ColorAccent).Render("|")
		}
		line := padLabel(i18n.T(f.labelKey), profileLabelWidth) + "  " + StyleValue.Render(val)
		if m.formField == f.field {
			rows = append(rows, StyleSelected.Render("> "+line))
		} else {
			rows = append(rows, StyleNormal.Render("  "+line))
		}
	}

	var statusLine string
	if m.formErr != "" {
		statusLine = StyleError.Render(m.formErr)
	}

	return lipgloss.JoinVertical(lipgloss.Left,
		title, "",
		lipgloss.JoinVertical(lipgloss.Left, rows...), "",
		statusLine, "",
		StyleHelp.Render(i18n.T("settings.profiles_help")),
	)
}

func isTextField(f profileField) bool {
	return f == fieldName || f == fieldTarget || f == fieldFilters
}

// --- value formatting helpers ---

func inheritOr(s string) string {
	if s == "" {
		return i18n.T("settings.profile_inherit")
	}
	return s
}

func inheritOrInt(p *int) string {
	if p == nil {
		return i18n.T("settings.profile_inherit")
	}
	return fmt.Sprintf("%d", *p)
}

func inheritOrBool(p *bool) string {
	if p == nil {
		return i18n.T("settings.profile_inherit")
	}
	if *p {
		return i18n.T("settings.on")
	}
	return i18n.T("settings.off")
}

func filtersLabel(f []string) string {
	if len(f) == 0 {
		return "—"
	}
	return strings.Join(f, ", ")
}

func filtersDisplay(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

// --- enum cycling helpers ---

func cycleStr(cur string, opts []string, dir int) string {
	idx := 0
	for i, o := range opts {
		if o == cur {
			idx = i
			break
		}
	}
	idx = (idx + dir + len(opts)) % len(opts)
	return opts[idx]
}

// cycleNetshield cycles inherit(nil) → 0 → 1 → 2 → inherit.
func cycleNetshield(cur *int, dir int) *int {
	states := []*int{nil, intp(0), intp(1), intp(2)}
	idx := 0
	for i, s := range states {
		if (s == nil && cur == nil) || (s != nil && cur != nil && *s == *cur) {
			idx = i
			break
		}
	}
	return states[(idx+dir+len(states))%len(states)]
}

// cycleBool3 cycles inherit(nil) → true → false → inherit.
func cycleBool3(cur *bool, dir int) *bool {
	states := []*bool{nil, boolp(true), boolp(false)}
	idx := 0
	for i, s := range states {
		if (s == nil && cur == nil) || (s != nil && cur != nil && *s == *cur) {
			idx = i
			break
		}
	}
	return states[(idx+dir+len(states))%len(states)]
}

func intp(v int) *int    { return &v }
func boolp(v bool) *bool { return &v }

func cloneInt(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneBool(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
