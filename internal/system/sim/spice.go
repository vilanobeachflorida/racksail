package sim

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/binary"
	"io"
	"strings"
	"sync"
)

// A simulated virtual machine's screen speaks enough of the SPICE protocol
// for a SPICE client, such as the panel's, to connect and show it: the link
// handshake of every channel, the main channel's list of channels, and a
// display channel with one surface the simulation draws on with solid
// fills, a title and the machine's name in large letters. What the client
// sends on the inputs channel is read and left unanswered.

// SPICE protocol numbers.
const (
	spiceMagic        = 0x51444552 // "REDQ"
	spiceMajor        = 2
	spiceMinor        = 2
	spiceChanMain     = 1
	spiceChanDisplay  = 2
	spiceChanInputs   = 3
	spiceCapAuthSel   = 0
	spiceCapAuthSpice = 1
	spiceCapMiniHdr   = 3
	spiceTicketBytes  = 128
	spicePubKeyBytes  = 162

	spiceMsgMainInit         = 103
	spiceMsgMainChannelsList = 104
	spiceMsgcAttachChannels  = 104
	spiceMsgSurfaceCreate    = 314
	spiceMsgDrawFill         = 302
	spiceMsgInputsInit       = 101
	spiceSurfaceFmt32xRGB    = 32
	spiceSurfacePrimary      = 1
	spiceMouseModeServer     = 1
	spiceBrushSolid          = 1
	spiceRopPut              = 1 << 3
)

// The screen's size and colors.
const (
	screenWidth  = 1024
	screenHeight = 768
	screenBack   = 0x0b1e3a
	screenText   = 0xe8eef7
	screenAccent = 0x2f8cff
)

var spiceKey = sync.OnceValues(func() ([]byte, error) {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		return nil, err
	}
	return x509.MarshalPKIXPublicKey(&key.PublicKey)
})

// simScreen is one connection to a simulated screen: what the client
// writes goes to the server's side, and what the server answers is read.
type simScreen struct {
	toServer   *io.PipeWriter
	fromServer *io.PipeReader
	name       string
	host       string
}

func newSimScreen(name, host string) *simScreen {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := &simScreen{toServer: inW, fromServer: outR, name: name, host: host}
	go func() {
		err := s.serve(inR, outW)
		inR.CloseWithError(err)
		outW.CloseWithError(err)
	}()
	return s
}

func (s *simScreen) Read(p []byte) (int, error)  { return s.fromServer.Read(p) }
func (s *simScreen) Write(p []byte) (int, error) { return s.toServer.Write(p) }
func (s *simScreen) Resize(cols, rows int) error { return nil }

func (s *simScreen) Close() error {
	s.toServer.Close()
	return s.fromServer.Close()
}

// serve answers one SPICE channel connection.
func (s *simScreen) serve(in io.Reader, out io.Writer) error {
	var hdr [16]byte
	if _, err := io.ReadFull(in, hdr[:]); err != nil {
		return err
	}
	le := binary.LittleEndian
	if le.Uint32(hdr[0:]) != spiceMagic {
		return io.ErrUnexpectedEOF
	}
	link := make([]byte, le.Uint32(hdr[12:]))
	if len(link) < 18 || len(link) > 4096 {
		return io.ErrUnexpectedEOF
	}
	if _, err := io.ReadFull(in, link); err != nil {
		return err
	}
	channel := link[4]
	key, err := spiceKey()
	if err != nil {
		return err
	}
	if len(key) != spicePubKeyBytes {
		key = append(key, make([]byte, spicePubKeyBytes)...)[:spicePubKeyBytes]
	}
	// The reply: no error, the key the ticket is encrypted with, and the
	// common capabilities, auth selection, SPICE auth and mini headers.
	var reply bytes.Buffer
	binary.Write(&reply, le, uint32(0))
	reply.Write(key)
	binary.Write(&reply, le, uint32(1))
	binary.Write(&reply, le, uint32(0))
	binary.Write(&reply, le, uint32(4+spicePubKeyBytes+12))
	binary.Write(&reply, le, uint32(1<<spiceCapAuthSel|1<<spiceCapAuthSpice|1<<spiceCapMiniHdr))
	var head bytes.Buffer
	binary.Write(&head, le, [4]uint32{spiceMagic, spiceMajor, spiceMinor, uint32(reply.Len())})
	if _, err := out.Write(append(head.Bytes(), reply.Bytes()...)); err != nil {
		return err
	}
	// The auth mechanism and the encrypted ticket. The simulated screen
	// asks for no password, so the ticket isn't read further.
	ticket := make([]byte, 4+spiceTicketBytes)
	if _, err := io.ReadFull(in, ticket); err != nil {
		return err
	}
	if err := binary.Write(out, le, uint32(0)); err != nil {
		return err
	}
	switch channel {
	case spiceChanMain:
		return s.serveMain(in, out)
	case spiceChanDisplay:
		return s.serveDisplay(in, out)
	case spiceChanInputs:
		if err := spiceMessage(out, spiceMsgInputsInit, []byte{0, 0}); err != nil {
			return err
		}
	}
	return spiceDrain(in, nil)
}

// spiceMessage writes one message with a mini header: its type and size.
func spiceMessage(out io.Writer, typ uint16, body []byte) error {
	var b bytes.Buffer
	binary.Write(&b, binary.LittleEndian, typ)
	binary.Write(&b, binary.LittleEndian, uint32(len(body)))
	b.Write(body)
	_, err := out.Write(b.Bytes())
	return err
}

// spiceDrain reads the client's messages until it goes away, calling fn
// with the type of each.
func spiceDrain(in io.Reader, fn func(typ uint16) error) error {
	var hdr [6]byte
	for {
		if _, err := io.ReadFull(in, hdr[:]); err != nil {
			if err == io.EOF || err == io.ErrClosedPipe {
				return nil
			}
			return err
		}
		size := binary.LittleEndian.Uint32(hdr[2:])
		if size > 1<<20 {
			return io.ErrUnexpectedEOF
		}
		if _, err := io.CopyN(io.Discard, in, int64(size)); err != nil {
			return err
		}
		if fn != nil {
			if err := fn(binary.LittleEndian.Uint16(hdr[:2])); err != nil {
				return err
			}
		}
	}
}

func (s *simScreen) serveMain(in io.Reader, out io.Writer) error {
	var init bytes.Buffer
	// Session ID, display channels, the mouse modes (the server's only),
	// no agent, its tokens, the media time and the memory hint.
	binary.Write(&init, binary.LittleEndian, [8]uint32{uint32(hash(s.name) & 0x7fffffff), 1, spiceMouseModeServer, spiceMouseModeServer, 0, 0, 0, 0})
	if err := spiceMessage(out, spiceMsgMainInit, init.Bytes()); err != nil {
		return err
	}
	return spiceDrain(in, func(typ uint16) error {
		if typ != spiceMsgcAttachChannels {
			return nil
		}
		var list bytes.Buffer
		binary.Write(&list, binary.LittleEndian, uint32(2))
		list.Write([]byte{spiceChanDisplay, 0, spiceChanInputs, 0})
		return spiceMessage(out, spiceMsgMainChannelsList, list.Bytes())
	})
}

func (s *simScreen) serveDisplay(in io.Reader, out io.Writer) error {
	var surface bytes.Buffer
	binary.Write(&surface, binary.LittleEndian, [5]uint32{0, screenWidth, screenHeight, spiceSurfaceFmt32xRGB, spiceSurfacePrimary})
	if err := spiceMessage(out, spiceMsgSurfaceCreate, surface.Bytes()); err != nil {
		return err
	}
	for _, r := range s.picture() {
		if err := spiceMessage(out, spiceMsgDrawFill, r.fill()); err != nil {
			return err
		}
	}
	return spiceDrain(in, nil)
}

// fillRect is a rectangle filled with one color.
type fillRect struct {
	top, left, bottom, right int
	color                    uint32
}

// fill is a DRAW_FILL message's body: the surface, the box, no clip, a
// solid brush, the put operation and no mask.
func (r fillRect) fill() []byte {
	var b bytes.Buffer
	le := binary.LittleEndian
	binary.Write(&b, le, [5]uint32{0, uint32(r.top), uint32(r.left), uint32(r.bottom), uint32(r.right)})
	b.WriteByte(0)
	b.WriteByte(spiceBrushSolid)
	binary.Write(&b, le, r.color)
	binary.Write(&b, le, uint16(spiceRopPut))
	b.WriteByte(0)
	binary.Write(&b, le, [3]uint32{0, 0, 0})
	return b.Bytes()
}

// picture is what the simulated screen shows: a background, a bar, and
// the machine's name with a line under it, in block letters.
func (s *simScreen) picture() []fillRect {
	out := []fillRect{
		{0, 0, screenHeight, screenWidth, screenBack},
		{0, 0, 48, screenWidth, screenAccent},
	}
	out = append(out, blockText("SIMULATED SCREEN", 14, 24, 3, screenBack)...)
	name := strings.ToUpper(s.name)
	if len(name) > 20 {
		name = name[:20]
	}
	out = append(out, blockText(name, 300, (screenWidth-len(name)*6*8)/2, 8, screenText)...)
	out = append(out, blockText("ON "+strings.ToUpper(s.host), 400, (screenWidth-(len(s.host)+3)*6*4)/2, 4, screenAccent)...)
	return out
}

// glyphs are 5x7 letters, one string per row, for the screen's text.
var glyphs = map[rune][7]string{
	'A': {" ### ", "#   #", "#   #", "#####", "#   #", "#   #", "#   #"},
	'B': {"#### ", "#   #", "#   #", "#### ", "#   #", "#   #", "#### "},
	'C': {" ### ", "#   #", "#    ", "#    ", "#    ", "#   #", " ### "},
	'D': {"#### ", "#   #", "#   #", "#   #", "#   #", "#   #", "#### "},
	'E': {"#####", "#    ", "#    ", "#### ", "#    ", "#    ", "#####"},
	'F': {"#####", "#    ", "#    ", "#### ", "#    ", "#    ", "#    "},
	'G': {" ### ", "#   #", "#    ", "# ###", "#   #", "#   #", " ####"},
	'H': {"#   #", "#   #", "#   #", "#####", "#   #", "#   #", "#   #"},
	'I': {"#####", "  #  ", "  #  ", "  #  ", "  #  ", "  #  ", "#####"},
	'J': {"  ###", "   # ", "   # ", "   # ", "#  # ", "#  # ", " ##  "},
	'K': {"#   #", "#  # ", "# #  ", "##   ", "# #  ", "#  # ", "#   #"},
	'L': {"#    ", "#    ", "#    ", "#    ", "#    ", "#    ", "#####"},
	'M': {"#   #", "## ##", "# # #", "# # #", "#   #", "#   #", "#   #"},
	'N': {"#   #", "##  #", "# # #", "#  ##", "#   #", "#   #", "#   #"},
	'O': {" ### ", "#   #", "#   #", "#   #", "#   #", "#   #", " ### "},
	'P': {"#### ", "#   #", "#   #", "#### ", "#    ", "#    ", "#    "},
	'Q': {" ### ", "#   #", "#   #", "#   #", "# # #", "#  # ", " ## #"},
	'R': {"#### ", "#   #", "#   #", "#### ", "# #  ", "#  # ", "#   #"},
	'S': {" ####", "#    ", "#    ", " ### ", "    #", "    #", "#### "},
	'T': {"#####", "  #  ", "  #  ", "  #  ", "  #  ", "  #  ", "  #  "},
	'U': {"#   #", "#   #", "#   #", "#   #", "#   #", "#   #", " ### "},
	'V': {"#   #", "#   #", "#   #", "#   #", "#   #", " # # ", "  #  "},
	'W': {"#   #", "#   #", "#   #", "# # #", "# # #", "## ##", "#   #"},
	'X': {"#   #", "#   #", " # # ", "  #  ", " # # ", "#   #", "#   #"},
	'Y': {"#   #", "#   #", " # # ", "  #  ", "  #  ", "  #  ", "  #  "},
	'Z': {"#####", "    #", "   # ", "  #  ", " #   ", "#    ", "#####"},
	'0': {" ### ", "#   #", "#  ##", "# # #", "##  #", "#   #", " ### "},
	'1': {"  #  ", " ##  ", "  #  ", "  #  ", "  #  ", "  #  ", " ### "},
	'2': {" ### ", "#   #", "    #", "   # ", "  #  ", " #   ", "#####"},
	'3': {"#### ", "    #", "    #", " ### ", "    #", "    #", "#### "},
	'4': {"#   #", "#   #", "#   #", "#####", "    #", "    #", "    #"},
	'5': {"#####", "#    ", "#    ", "#### ", "    #", "    #", "#### "},
	'6': {" ### ", "#    ", "#    ", "#### ", "#   #", "#   #", " ### "},
	'7': {"#####", "    #", "   # ", "  #  ", " #   ", " #   ", " #   "},
	'8': {" ### ", "#   #", "#   #", " ### ", "#   #", "#   #", " ### "},
	'9': {" ### ", "#   #", "#   #", " ####", "    #", "    #", " ### "},
	'-': {"     ", "     ", "     ", "#####", "     ", "     ", "     "},
	'.': {"     ", "     ", "     ", "     ", "     ", " ##  ", " ##  "},
}

// blockText draws text in block letters of scale pixels, each letter six
// of its pixels wide, as one rectangle per run of lit pixels in a row.
func blockText(text string, top, left, scale int, color uint32) []fillRect {
	var out []fillRect
	for i, r := range text {
		g, ok := glyphs[r]
		if !ok {
			continue
		}
		x0 := left + i*6*scale
		for row, line := range g {
			for col := 0; col < len(line); {
				if line[col] != '#' {
					col++
					continue
				}
				end := col
				for end < len(line) && line[end] == '#' {
					end++
				}
				out = append(out, fillRect{
					top: top + row*scale, left: x0 + col*scale, bottom: top + (row+1)*scale, right: x0 + end*scale, color: color,
				})
				col = end
			}
		}
	}
	return out
}
