package tui

import (
	"os"
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// The screens draw the mark, the code that opens the panel and their lists
// with characters that Debian's console fonts leave out: most have no half
// blocks, and none has the tick. The kernel shows a diamond in their place,
// and no phone reads a code full of those. So the screens add what is missing
// to the font of the console they are on.

// fontEvery is how often the console's font is looked at again: a graphics
// driver that starts late brings back the font without the additions.
const fontEvery = 5 * time.Second

// drawing is a character the screens draw with, 8 pixels by 16, the leftmost
// in the highest bit. It is stretched to the font's size.
type drawing struct {
	char uint16
	rows [16]uint8
}

// drawings are in the order they matter, for a font with little room.
var drawings = []drawing{
	{'▀', [16]uint8{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}},
	{'▄', [16]uint8{8: 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}},
	{'█', [16]uint8{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}},
	{'✓', [16]uint8{6: 0x02, 0x02, 0x04, 0x04, 0x48, 0x28, 0x30, 0x10}},
	{'✗', [16]uint8{6: 0x42, 0x42, 0x24, 0x18, 0x18, 0x24, 0x42, 0x42}},
	{'›', [16]uint8{5: 0x20, 0x20, 0x10, 0x10, 0x08, 0x10, 0x10, 0x20, 0x20}},
	{'‹', [16]uint8{5: 0x08, 0x08, 0x10, 0x10, 0x20, 0x10, 0x10, 0x08, 0x08}},
	{'□', [16]uint8{7: 0x7f, 0x41, 0x41, 0x41, 0x41, 0x41, 0x7f}},
	{'…', [16]uint8{12: 0x49, 0x49}},
}

// glyph draws d in a font's size, in rows of whole bytes.
func (d drawing) glyph(width, height int) []byte {
	row := (width + 7) / 8
	out := make([]byte, row*height)
	for y := range height {
		for x := range width {
			if d.rows[y*16/height]&(0x80>>(x*8/width)) != 0 {
				out[y*row+x/8] |= 0x80 >> (x % 8)
			}
		}
	}
	return out
}

// charGlyph is a character and the place in the font of the glyph that draws
// it, laid out as the kernel's struct unipair.
type charGlyph struct{ Char, Glyph uint16 }

// consoleFont is a Linux console's font: 256 or 512 glyphs of one size, and
// which of them draws which character.
type consoleFont struct {
	width, height int
	glyphs        [][]byte
	chars         []charGlyph
}

// lacking are the drawings chars has no glyph for.
func lacking(chars []charGlyph) []drawing {
	has := map[uint16]bool{}
	for _, c := range chars {
		has[c.Char] = true
	}
	return slices.DeleteFunc(slices.Clone(drawings), func(d drawing) bool { return has[d.char] })
}

// halfBlocks reports whether a font with these characters draws the mark and
// the code.
func halfBlocks(chars []charGlyph) bool {
	return !slices.ContainsFunc(lacking(chars), func(d drawing) bool { return d.char == '▀' || d.char == '▄' || d.char == '█' })
}

// add draws what the font lacks of the drawings into it, as far as it has
// room, and returns the characters another glyph draws from then on.
//
// Debian's fonts use all of their places, but many draw two characters the
// same, such as a comma and a low quotation mark, and one glyph will do for
// both. A font of 256 glyphs without enough of those grows to 512.
func (f *consoleFont) add() []charGlyph {
	want := lacking(f.chars)
	if len(want) == 0 {
		return nil
	}
	drawn := map[uint16][]uint16{}
	for _, c := range f.chars {
		drawn[c.Glyph] = append(drawn[c.Glyph], c.Char)
	}
	// The places to draw in are the ones nothing uses, then those of a glyph
	// whose twin can draw its characters. The first 128 stay as they are,
	// since the kernel draws ASCII with them when it has no map.
	var free, twins []uint16
	twin := map[uint16]uint16{}
	first := map[string]uint16{}
	for i, g := range f.glyphs {
		place := uint16(i)
		other, twice := first[string(g)]
		switch {
		case len(drawn[place]) == 0:
			if place >= 128 {
				free = append(free, place)
			}
		case !twice:
			first[string(g)] = place
		case place >= 128:
			twins, twin[place] = append(twins, place), other
		}
	}
	free = append(free, twins...)
	if len(free) < len(want) && len(f.glyphs) == 256 {
		for i := range 256 {
			f.glyphs = append(f.glyphs, make([]byte, len(f.glyphs[0])))
			free = append(free, uint16(256+i))
		}
	}
	var changed []charGlyph
	for i, d := range want[:min(len(want), len(free))] {
		place := free[i]
		for _, c := range drawn[place] {
			changed = append(changed, charGlyph{c, twin[place]})
		}
		f.glyphs[place] = d.glyph(f.width, f.height)
		changed = append(changed, charGlyph{d.char, place})
	}
	f.chars = slices.DeleteFunc(f.chars, func(c charGlyph) bool {
		return slices.ContainsFunc(changed, func(n charGlyph) bool { return n.Char == c.Char })
	})
	f.chars = append(f.chars, changed...)
	return changed
}

// CompleteFont adds the characters the screens draw with to the font of a
// Linux console that lacks them, and reports whether the screen draws the
// mark and the codes. Other terminals have fonts of their own.
func CompleteFont(screen *os.File) bool {
	if screen == nil {
		return true
	}
	blocks, _ := completeFont(screen)
	return blocks
}

// fontMsg says whether the screen's font has the half blocks, and whether it
// was just completed.
type fontMsg struct{ blocks, changed bool }

// watchFont completes the screen's font after a while.
func (m *Model) watchFont(after time.Duration) tea.Cmd {
	if m.screen == nil {
		return nil
	}
	return tea.Tick(after, func(time.Time) tea.Msg {
		blocks, changed := completeFont(m.screen)
		return fontMsg{blocks, changed}
	})
}

// fontUpdate takes in what became of the screen's font. The kernel keeps what
// it drew in place of a character the font lacked, so once the font has it,
// all of the screen is written again, which asking for its size does.
func (m *Model) fontUpdate(msg fontMsg) tea.Cmd {
	m.blocks = msg.blocks
	if msg.changed {
		return tea.Batch(m.watchFont(fontEvery), tea.WindowSize())
	}
	return m.watchFont(fontEvery)
}
