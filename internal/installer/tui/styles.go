package tui

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// styles paint text in the theme's console palette at the terminal's color
// depth: 16 colors on the Linux console, more on a terminal that has them,
// none with NO_COLOR or on a dumb serial terminal.
type styles struct {
	pal   theme.Console
	depth theme.ColorDepth
}

func (s styles) paint(role theme.ConsoleRole, text string) string {
	return s.pal.Paint(role, s.depth, text)
}

func (s styles) accent(text string) string  { return s.paint(theme.ConsoleAccent, text) }
func (s styles) success(text string) string { return s.paint(theme.ConsoleSuccess, text) }
func (s styles) warning(text string) string { return s.paint(theme.ConsoleWarning, text) }
func (s styles) danger(text string) string  { return s.paint(theme.ConsoleDanger, text) }

func (s styles) sgr(on, off, text string) string {
	if s.depth == theme.NoColor || text == "" {
		return text
	}
	return "\x1b[" + on + "m" + text + "\x1b[" + off + "m"
}

func (s styles) bold(text string) string { return s.sgr("1", "22", text) }
func (s styles) dim(text string) string  { return s.sgr("2", "22", text) }

// canvas lays a screen on the palette's background where the terminal has
// a color near it: each line starts in the background and the text color,
// takes them up again after every reset inside it, and is filled to width
// columns, so the screen is the background wherever nothing is drawn.
// Elsewhere the screen stays on the terminal's own background, which on the
// Linux console is the palette's while the installer runs (see
// theme.Console.LinuxPalette).
func (s styles) canvas(screen string, width int) string {
	bg := s.pal.BackgroundSGR(s.depth)
	if bg == "" {
		return screen
	}
	on := bg + s.pal.SGR(theme.ConsoleForeground, s.depth)
	lines := strings.Split(screen, "\n")
	for i, l := range lines {
		l = strings.ReplaceAll(l, "\x1b[0m", "\x1b[0m"+on)
		lines[i] = on + l + strings.Repeat(" ", max(0, width-visibleLen(l))) + "\x1b[0m"
	}
	return strings.Join(lines, "\n")
}

// header is the line at the top of every screen of the installer and of
// the server's console: what it is and its version, then the screen's
// title.
func (s styles) header(name, title, version string, width int) string {
	left := name
	if version != "" {
		left += " " + version
	}
	gap := width - utf8.RuneCountInString(left) - utf8.RuneCountInString(title)
	if gap < 2 {
		gap = 2
	}
	return s.accent(s.bold(left)) + strings.Repeat(" ", gap) + s.bold(title)
}

// meter draws a password's strength out of three.
func (s styles) meter(w i18n.Words, score int, problem string) string {
	bar := strings.Repeat("■", score) + strings.Repeat("□", 3-score)
	switch score {
	case 0:
		return s.danger(bar + " " + w.Say("installer.meter.weak", "problem", problem))
	case 1:
		return s.warning(bar + " " + w.Say("installer.meter.fair"))
	case 2:
		return s.success(bar + " " + w.Say("installer.meter.good"))
	}
	return s.success(bar + " " + w.Say("installer.meter.strong"))
}

// bar draws how far the install has got.
func (s styles) bar(done, total, width int) string {
	if total <= 0 {
		total = 1
	}
	filled := done * width / total
	return s.accent(strings.Repeat("█", filled)) + s.dim(strings.Repeat("░", width-filled)) + fmt.Sprintf(" %d/%d", done, total)
}

// pad fills text with spaces to width characters, so what follows lines up.
func pad(text string, width int) string {
	return text + strings.Repeat(" ", max(0, width-utf8.RuneCountInString(text)))
}

// wrap breaks text into lines of at most width characters at spaces.
func wrap(text string, width int) string {
	var out []string
	for _, para := range strings.Split(text, "\n") {
		line := ""
		for _, word := range strings.Fields(para) {
			switch {
			case line == "":
				line = word
			case utf8.RuneCountInString(line)+1+utf8.RuneCountInString(word) > width:
				out = append(out, line)
				line = word
			default:
				line += " " + word
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// humanBytes writes a disk's size the way its label does, in decimal units.
func humanBytes(n int64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 4; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.0f %cB", float64(n)/float64(div), "kMGTP"[exp])
}
