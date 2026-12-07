package theme

import (
	"bytes"
	"fmt"
)

// iconLayout is the icon catalogs show for a theme, as the built-in
// Racksail theme's item has it: light mode on the left and dark mode on
// the right, each with its brand band, a line of muted text and an accent
// button, in a rounded square outlined in light mode's strong border.
const iconLayout = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
  <path d="M7 2h5v20H7a5 5 0 0 1-5-5V7a5 5 0 0 1 5-5z" fill="%[1]s"/>
  <path d="M12 2h5a5 5 0 0 1 5 5v10a5 5 0 0 1-5 5h-5z" fill="%[2]s"/>
  <path d="M2 7a5 5 0 0 1 5-5h5v5z" fill="%[3]s"/>
  <path d="M12 2h5a5 5 0 0 1 5 5H12z" fill="%[4]s"/>
  <rect x="4.5" y="10" width="5" height="1.5" rx=".75" fill="%[5]s"/>
  <rect x="14.5" y="10" width="5" height="1.5" rx=".75" fill="%[6]s"/>
  <rect x="4.5" y="15" width="5" height="3" rx="1.5" fill="%[7]s"/>
  <rect x="14.5" y="15" width="5" height="3" rx="1.5" fill="%[8]s"/>
  <rect x="2.5" y="2.5" width="19" height="19" rx="4.5" fill="none" stroke="%[9]s"/>
</svg>
`

// Icon draws the theme in its own colors as the SVG icon a catalog lists it
// with. Colors are written as #RRGGBB whatever the theme wrote, so the icon
// holds nothing but drawing elements and hex colors.
func (t *Theme) Icon() ([]byte, error) {
	l, d := t.Tokens.Light, t.Tokens.Dark
	var colors []any
	for _, c := range []Color{l.Surface, d.Surface, l.Brand, d.Brand, l.TextMuted, d.TextMuted, l.Accent, d.Accent, l.BorderStrong} {
		rgb, err := c.Parse()
		if err != nil {
			return nil, err
		}
		colors = append(colors, string(rgb.Hex()))
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, iconLayout, colors...)
	return b.Bytes(), nil
}
