package tui

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// disksScreen chooses the disks and how they are laid out, says what is on
// them, and offers to keep the data of a Racksail system already there.
type disksScreen struct {
	disks    []system.Disk
	selected map[string]bool
	cursor   int
	form     form
	err      string
}

func newDisksScreen(m *Model) *disksScreen {
	s := &disksScreen{disks: m.machine.Candidates(), selected: map[string]bool{}}
	for _, d := range m.answers.Disks.Devices {
		s.selected[d] = true
	}
	if len(s.selected) == 0 && len(s.disks) > 0 {
		s.selected[s.disks[0].Path] = true
	}
	layout := choice("layout", m.say("installer.disks.layout"), []string{m.say("installer.disks.layout.single"), m.say("installer.disks.layout.mirror"), m.say("installer.disks.layout.custom")}, []string{"single", "mirror", "custom"})
	profile := choice("profile", m.say("installer.disks.profile"), []string{"single", "raid1", "raid1c3", "raid10"}, []string{"single", "raid1", "raid1c3", "raid10"})
	profile.shown = func() bool { return layout.value() == "custom" }
	keep := choice("keep", m.say("installer.disks.existing"), []string{m.say("installer.disks.existing.erase"), m.say("installer.disks.existing.keep")}, []string{"erase", "keep"})
	keep.shown = func() bool { return s.racksailChosen(m) }
	s.form.fields = []*field{layout, profile, keep}
	if m.answers.Disks.Layout != "" {
		layout.set(m.answers.Disks.Layout)
	}
	if len(s.selected) == 2 && m.answers.Disks.Layout == "" {
		layout.set("mirror")
	}
	profile.set(m.answers.Disks.Profile)
	if m.answers.Disks.KeepData {
		keep.set("keep")
	}
	return s
}

func (*disksScreen) title(m *Model) string { return m.say("installer.disks.title") }
func (*disksScreen) help(m *Model) string {
	return m.say("installer.disks.help")
}

// racksailChosen reports whether a chosen disk holds a Racksail system.
func (s *disksScreen) racksailChosen(m *Model) bool {
	for _, f := range m.machine.Rescuable() {
		for _, d := range f.Disks {
			if s.selected[d] {
				return true
			}
		}
	}
	return false
}

// rows are the disks, then the form's visible fields.
func (s *disksScreen) rows() int {
	n := len(s.disks)
	for i := range s.form.fields {
		if s.form.visible(i) {
			n++
		}
	}
	return n
}

// fieldAt returns the form's index of a row past the disks.
func (s *disksScreen) fieldAt(row int) int {
	row -= len(s.disks)
	for i := range s.form.fields {
		if !s.form.visible(i) {
			continue
		}
		if row == 0 {
			return i
		}
		row--
	}
	return -1
}

func (s *disksScreen) chosen() []string {
	var out []string
	for _, d := range s.disks {
		if s.selected[d.Path] {
			out = append(out, d.Path)
		}
	}
	return out
}

func (s *disksScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	k, ok := msg.(tea.KeyMsg)
	if !ok {
		return nil, nil
	}
	switch k.String() {
	case "esc":
		return nil, m.goBack()
	case "up", "shift+tab":
		if s.cursor > 0 {
			s.cursor--
		}
	case "down", "tab":
		if s.cursor < s.rows()-1 {
			s.cursor++
		}
	case " ", "x":
		if s.cursor < len(s.disks) {
			p := s.disks[s.cursor].Path
			s.selected[p] = !s.selected[p]
			s.err = ""
			if s.cursor >= s.rows() {
				s.cursor = s.rows() - 1
			}
			return nil, nil
		}
		fallthrough
	case "left", "right", "h", "l":
		if i := s.fieldAt(s.cursor); i >= 0 {
			s.form.focus = i
			s.form.update(k)
			s.err = ""
		}
	case "enter":
		d, err := s.read(m)
		if err != nil {
			s.err = err.Error()
			return nil, nil
		}
		m.answers.Disks = d
		return nil, m.go2(newAccountScreen(m))
	}
	return nil, nil
}

// read turns the choices into the disks answer, checking them the way the
// install will.
func (s *disksScreen) read(m *Model) (installer.Disks, error) {
	d := installer.Disks{Layout: s.form.value("layout"), Devices: s.chosen()}
	if d.Layout == "custom" {
		d.Profile = s.form.value("profile")
	}
	d.KeepData = s.racksailChosen(m) && s.form.value("keep") == "keep"
	switch {
	case len(s.disks) == 0:
		return d, errors.New(m.say("installer.disks.none"))
	case len(d.Devices) == 0:
		return d, errors.New(m.say("installer.disks.choose"))
	case d.Layout == "single" && len(d.Devices) > 1:
		return d, errors.New(m.say("installer.disks.single_takes_one"))
	case d.Layout == "mirror" && len(d.Devices) != 2:
		return d, errors.New(m.say("installer.disks.mirror_takes_two"))
	}
	if _, err := installer.PlanLayout(d, m.machine.Disks, runtime.GOARCH); err != nil {
		return d, err
	}
	return d, nil
}

func (s *disksScreen) view(m *Model) string {
	var b strings.Builder
	b.WriteString(wrap(m.say("installer.disks.lead"), 76))
	b.WriteString("\n\n")
	if len(s.disks) == 0 {
		b.WriteString(m.st.warning(m.say("installer.disks.none_found")) + "\n")
	}
	found := map[string][]string{}
	for _, f := range m.machine.Found {
		for _, d := range f.Disks {
			found[d] = append(found[d], f.DescribeIn(m.w))
		}
	}
	for i, d := range s.disks {
		box := "[ ]"
		if s.selected[d.Path] {
			box = "[x]"
		}
		line := fmt.Sprintf("%s %-8s %7s  %-6s %s", box, strings.TrimPrefix(d.Path, "/dev/"), humanBytes(d.SizeBytes), d.Transport, d.Model)
		if i == s.cursor {
			line = m.st.accent("› " + line)
		} else {
			line = "  " + line
		}
		b.WriteString(line + "\n")
		for _, what := range found[d.Path] {
			b.WriteString("      " + m.st.dim(wrap(m.say("installer.disks.holds", "what", what), 70)) + "\n")
		}
	}
	b.WriteString("\n")
	f := s.form
	f.focus = s.fieldAt(s.cursor)
	if f.focus < 0 {
		f.focus = len(f.fields) // nothing of the form is focused
		b.WriteString(viewUnfocused(&f, m.st))
	} else {
		b.WriteString(f.view(m.st))
	}
	if s.err != "" {
		b.WriteString("\n" + m.st.danger(wrap(s.err, 76)) + "\n")
	}
	if m.machine.Disks != nil && slices.ContainsFunc(m.machine.Disks, func(d system.Disk) bool { return d.System }) {
		b.WriteString("\n" + m.st.dim(m.say("installer.disks.own_media")) + "\n")
	}
	return b.String()
}

// viewUnfocused draws a form none of whose fields has the focus.
func viewUnfocused(f *form, st styles) string {
	saved := f.focus
	f.focus = -1
	out := f.view(st)
	f.focus = saved
	return out
}
