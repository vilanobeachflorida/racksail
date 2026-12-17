package tui

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boombuler/barcode/qr"

	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// aFont has as many glyphs as places, no two of them the same, each drawing
// one character: ASCII in its own places, and others after it.
func aFont(places, width, height int) *consoleFont {
	f := &consoleFont{width: width, height: height}
	for i := range places {
		g := make([]byte, (width+7)/8*height)
		g[0], g[1] = byte(i), byte(i>>8)
		f.glyphs = append(f.glyphs, g)
		char := uint16(i)
		if i >= 128 {
			char = uint16(0x1000 + i)
		}
		f.chars = append(f.chars, charGlyph{char, uint16(i)})
	}
	return f
}

// glyphOf is what the font draws a character with.
func (f *consoleFont) glyphOf(char rune) []byte {
	for _, c := range f.chars {
		if rune(c.Char) == char {
			return f.glyphs[c.Glyph]
		}
	}
	return nil
}

func TestTheFontGetsWhatItLacks(t *testing.T) {
	all := make([]rune, 0, len(drawings))
	for _, d := range drawings {
		all = append(all, rune(d.char))
	}

	// A font that uses all of its places draws some characters the same,
	// as Debian's do.
	f := aFont(512, 8, 16)
	for i := range 12 {
		f.glyphs[300+i] = bytes.Clone(f.glyphs[40+i])
	}
	before := aFont(512, 8, 16)
	before.glyphs = slices.Clone(f.glyphs)
	changed := f.add()
	if len(f.glyphs) != 512 || len(lacking(f.chars)) != 0 || !halfBlocks(f.chars) {
		t.Fatalf("with %d glyphs, the font still lacks %d characters", len(f.glyphs), len(lacking(f.chars)))
	}
	for _, c := range before.chars {
		if !bytes.Equal(f.glyphOf(rune(c.Char)), before.glyphs[c.Glyph]) {
			t.Errorf("%U is drawn with other pixels than before", c.Char)
		}
	}
	for i := range 128 {
		if !bytes.Equal(f.glyphs[i], before.glyphs[i]) {
			t.Errorf("place %d of ASCII changed", i)
		}
	}
	if want := 2 * len(all); len(changed) != want {
		t.Errorf("%d characters changed place, want the %d new ones and as many that gave way", len(changed), want/2)
	}
	if again := f.add(); len(again) != 0 {
		t.Errorf("a complete font changes again: %v", again)
	}

	// A small font without room grows, and keeps its own characters.
	f = aFont(256, 16, 32)
	f.add()
	if len(f.glyphs) != 512 || len(lacking(f.chars)) != 0 || !bytes.Equal(f.glyphOf('A'), aFont(256, 16, 32).glyphs['A']) {
		t.Errorf("a font of 256 glyphs has %d after and lacks %d characters", len(f.glyphs), len(lacking(f.chars)))
	}

	// One with a single place to spare can't draw half blocks, and one
	// without any stays as it is.
	f = aFont(512, 8, 16)
	f.chars = slices.DeleteFunc(f.chars, func(c charGlyph) bool { return c.Glyph == 400 })
	if changed := f.add(); len(changed) != 1 || changed[0] != (charGlyph{'▀', 400}) || halfBlocks(f.chars) {
		t.Errorf("with one free place the font takes %v", changed)
	}
	if changed := aFont(512, 8, 16).add(); len(changed) != 0 {
		t.Errorf("a full font takes %v", changed)
	}
}

// What the console draws is the code: every module is light or dark over its
// whole size, in whatever size of font, with no gaps between them.
func TestTheFontDrawsTheCode(t *testing.T) {
	const url = "https://203.0.113.10:8443"
	want, err := qr.Encode(url, qr.M, qr.Auto)
	if err != nil {
		t.Fatal(err)
	}
	text, err := installer.QRCode(url)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for _, size := range [][2]int{{8, 8}, {8, 14}, {8, 15}, {8, 16}, {6, 12}, {10, 20}, {11, 22}, {16, 28}, {16, 30}, {24, 43}, {64, 118}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			f := aFont(256, size[0], size[1])
			f.chars = slices.DeleteFunc(f.chars, func(c charGlyph) bool { return c.Char == ' ' })
			f.glyphs = append(f.glyphs, make([]byte, (size[0]+7)/8*size[1]))
			f.chars = append(f.chars, charGlyph{' ', 256})
			f.glyphs = append(f.glyphs, aFont(512, size[0], size[1]).glyphs[257:]...)
			for i := range 20 {
				f.glyphs[490+i] = f.glyphs['a'+i]
			}
			f.add()
			light := func(x, y int) bool {
				g := f.glyphOf([]rune(lines[y/size[1]])[x/size[0]])
				if g == nil {
					t.Fatalf("the font lacks a character of the code")
				}
				x, y = x%size[0], y%size[1]
				return g[y*((size[0]+7)/8)+x/8]&(0x80>>(x%8)) != 0
			}
			modules := want.Bounds().Dx()
			upper := (size[1] + 1) / 2
			for my := range modules {
				for mx := range modules {
					r, _, _, _ := want.At(mx, my).RGBA()
					top, rows := (my+4)/2*size[1], upper
					if my%2 == 1 {
						top, rows = top+upper, size[1]-upper
					}
					for y := top; y < top+rows; y++ {
						for x := (mx + 4) * size[0]; x < (mx+5)*size[0]; x++ {
							if light(x, y) != (r > 0x7fff) {
								t.Fatalf("pixel %d,%d of module %d,%d is wrong", x, y, mx, my)
							}
						}
					}
				}
			}
		})
	}
}

func TestAScreenThatCantDrawTheCodeDoesWithout(t *testing.T) {
	m := NewConsole(context.Background(), &fakeConsole{}, ConsoleOptions{Version: "1.2.3", Palette: theme.Default().Console, Depth: theme.NoColor})
	m.width, m.height = 80, 25
	s, code := (&fakeConsole{}).Status(context.Background())
	m.Update(consoleStatusMsg{status: s, code: code})
	if view := m.View(); !strings.Contains(view, "▀") || !strings.Contains(view, "scan the code") {
		t.Errorf("the status lacks the code to scan:\n%s", view)
	}
	m.Update(fontMsg{blocks: false})
	for _, urls := range [][]string{s.PanelURLs, nil} {
		s.PanelURLs = urls
		m.Update(consoleStatusMsg{status: s, code: code})
		// The text starts at the screen's edge instead of beside the code or
		// the mark.
		if view := m.View(); strings.ContainsAny(view, "▀▄█") || strings.Contains(view, "scan the code") || !strings.Contains(view, "\nAgent") {
			t.Errorf("without half blocks, and with the addresses %v, the status is:\n%s", urls, view)
		}
	}
}

func TestTheResetLinkIsWholeAndCanBeScanned(t *testing.T) {
	m := NewConsole(context.Background(), &fakeConsole{}, ConsoleOptions{Version: "1.2.3", Palette: theme.Default().Console, Depth: theme.NoColor})
	link := "https://203.0.113.10:8443/activate#rsi_" + strings.Repeat("k3yS", 11)
	for _, height := range []int{25, 48} {
		m.width, m.height = 80, height
		m.cur = newPanelResetScreen(m)
		m.Update(panelResetMsg{resp: installer.ConsoleResponse{Link: link, ExpiresAt: time.Now().Add(time.Hour)}})
		view := m.View()
		lines := strings.Split(view, "\n")
		if len(lines) > height {
			t.Errorf("on %d lines the link takes %d:\n%s", height, len(lines), view)
		}
		for _, l := range lines {
			if w := visibleWidth(l); w > 80 {
				t.Errorf("a line is %d wide: %q", w, l)
			}
		}
		if !strings.Contains(strings.ReplaceAll(view, "\n  ", ""), link) {
			t.Errorf("the link %s isn't there whole:\n%s", link, view)
		}
		if scan := strings.Contains(view, "scan the code"); scan != (height == 48) || scan != strings.Contains(view, "▀") {
			t.Errorf("on %d lines the code is there: %v:\n%s", height, scan, view)
		}
	}
}
