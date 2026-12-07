package tui

import (
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

// fieldKind is what a form field takes.
type fieldKind int

const (
	textField fieldKind = iota
	secretField
	choiceField
)

// field is one line of a form.
type field struct {
	key   string
	label string
	kind  fieldKind
	input textinput.Model
	// choices are a choice field's labels and values its answers.
	choices []string
	values  []string
	choice  int
	// shown reports whether the field applies, such as the gateway only
	// for a static address.
	shown func() bool
	// note is shown after the field, such as a password's strength.
	note func() string
	err  string
}

func (f *field) value() string {
	if f.kind == choiceField {
		if f.choice < len(f.values) {
			return f.values[f.choice]
		}
		return ""
	}
	return strings.TrimSpace(f.input.Value())
}

func (f *field) set(v string) {
	if f.kind == choiceField {
		for i, val := range f.values {
			if val == v {
				f.choice = i
			}
		}
		return
	}
	f.input.SetValue(v)
}

func newInput(placeholder string, limit int) textinput.Model {
	in := textinput.New()
	in.Prompt = ""
	in.Placeholder = placeholder
	in.CharLimit = limit
	in.Width = 44
	// A blinking cursor redraws the screen twice a second, which a serial
	// console's log fills with.
	in.Cursor.SetMode(cursor.CursorStatic)
	return in
}

func text(key, label, placeholder string, limit int) *field {
	return &field{key: key, label: label, kind: textField, input: newInput(placeholder, limit)}
}

func secret(key, label string) *field {
	f := &field{key: key, label: label, kind: secretField, input: newInput("", 256)}
	f.input.EchoMode = textinput.EchoPassword
	f.input.EchoCharacter = '•'
	return f
}

func choice(key, label string, labels, values []string) *field {
	return &field{key: key, label: label, kind: choiceField, choices: labels, values: values}
}

// form is a column of fields, one of them focused.
type form struct {
	fields []*field
	focus  int
}

func (f *form) get(key string) *field {
	for _, fl := range f.fields {
		if fl.key == key {
			return fl
		}
	}
	return nil
}

func (f *form) value(key string) string { return f.get(key).value() }

func (f *form) visible(i int) bool {
	fl := f.fields[i]
	return fl.shown == nil || fl.shown()
}

func (f *form) focusField() tea.Cmd {
	var cmd tea.Cmd
	for i, fl := range f.fields {
		if i == f.focus && fl.kind != choiceField {
			cmd = fl.input.Focus()
		} else {
			fl.input.Blur()
		}
	}
	return cmd
}

// move focuses the next visible field in the direction given.
func (f *form) move(dir int) tea.Cmd {
	for i := f.focus + dir; i >= 0 && i < len(f.fields); i += dir {
		if f.visible(i) {
			f.focus = i
			break
		}
	}
	return f.focusField()
}

// clearErrors forgets the mistakes the form showed.
func (f *form) clearErrors() {
	for _, fl := range f.fields {
		fl.err = ""
	}
}

// fail marks the field with a mistake and focuses it.
func (f *form) fail(key, msg string) tea.Cmd {
	for i, fl := range f.fields {
		if fl.key == key {
			fl.err = msg
			f.focus = i
		}
	}
	return f.focusField()
}

// update handles a key for the form. done is true when Enter was pressed
// on the last visible field, which submits it.
func (f *form) update(msg tea.Msg) (cmd tea.Cmd, submit bool) {
	k, ok := msg.(tea.KeyMsg)
	if !ok {
		return nil, false
	}
	fl := f.fields[f.focus]
	switch k.String() {
	case "up", "shift+tab":
		return f.move(-1), false
	case "down", "tab":
		return f.move(1), false
	case "enter":
		last := true
		for i := f.focus + 1; i < len(f.fields); i++ {
			if f.visible(i) {
				last = false
			}
		}
		if last {
			return nil, true
		}
		return f.move(1), false
	}
	if fl.kind == choiceField {
		switch k.String() {
		case "left", "h":
			fl.choice = (fl.choice + len(fl.choices) - 1) % len(fl.choices)
		case "right", "l", " ":
			fl.choice = (fl.choice + 1) % len(fl.choices)
		}
		return nil, false
	}
	fl.err = ""
	fl.input, cmd = fl.input.Update(msg)
	return cmd, false
}

// view draws the form's visible fields.
func (f *form) view(st styles) string {
	width := 0
	for i, fl := range f.fields {
		if f.visible(i) && utf8.RuneCountInString(fl.label) > width {
			width = utf8.RuneCountInString(fl.label)
		}
	}
	var b strings.Builder
	for i, fl := range f.fields {
		if !f.visible(i) {
			continue
		}
		marker := "  "
		label := fl.label + strings.Repeat(" ", width-utf8.RuneCountInString(fl.label))
		if i == f.focus {
			marker = st.accent("› ")
			label = st.bold(label)
		}
		var value string
		if fl.kind == choiceField {
			var opts []string
			for j, c := range fl.choices {
				if j == fl.choice {
					if i == f.focus {
						c = st.accent("‹ " + c + " ›")
					} else {
						c = st.bold(c)
					}
					opts = append(opts, c)
				}
			}
			value = strings.Join(opts, " ")
		} else {
			value = fl.input.View()
		}
		b.WriteString(marker + label + "  " + value + "\n")
		// Notes and mistakes sit under the value, every line of them.
		indent := strings.Repeat(" ", width+4)
		if fl.note != nil {
			if n := fl.note(); n != "" {
				for _, line := range strings.Split(n, "\n") {
					b.WriteString(indent + line + "\n")
				}
			}
		}
		if fl.err != "" {
			for _, line := range strings.Split(wrap(fl.err, 76-len(indent)), "\n") {
				b.WriteString(indent + st.danger(line) + "\n")
			}
		}
	}
	return b.String()
}

// menu is a list to choose one item from.
type menu struct {
	items  []menuItem
	cursor int
}

type menuItem struct {
	key   string
	label string
	note  string
}

func (mn *menu) update(msg tea.Msg) (chosen string) {
	k, ok := msg.(tea.KeyMsg)
	if !ok || len(mn.items) == 0 {
		return ""
	}
	switch k.String() {
	case "up", "k", "shift+tab":
		mn.cursor = (mn.cursor + len(mn.items) - 1) % len(mn.items)
	case "down", "j", "tab":
		mn.cursor = (mn.cursor + 1) % len(mn.items)
	case "enter":
		return mn.items[mn.cursor].key
	}
	return ""
}

func (mn *menu) view(st styles) string {
	var b strings.Builder
	for i, it := range mn.items {
		if i == mn.cursor {
			b.WriteString(st.accent("› " + st.bold(it.label)))
		} else {
			b.WriteString("  " + it.label)
		}
		if it.note != "" {
			b.WriteString("  " + st.dim(it.note))
		}
		b.WriteString("\n")
	}
	return b.String()
}
