package tui

import (
	"errors"
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The requests of linux/kd.h the console's font is read and loaded with.
const (
	ioctlGetChars = 0x4b66 // GIO_UNIMAP
	ioctlSetChars = 0x4b67 // PIO_UNIMAP
	ioctlFont     = 0x4b72 // KDFONTOP

	fontSet     = 0 // KD_FONT_OP_SET
	fontGet     = 1 // KD_FONT_OP_GET
	fontSetTall = 4 // KD_FONT_OP_SET_TALL
	fontGetTall = 5 // KD_FONT_OP_GET_TALL
)

// The largest font the kernel takes, and how many rows it keeps of each glyph
// of one that isn't tall, whatever the font's height.
const (
	maxGlyphs, maxWidth, maxHeight = 512, 64, 128

	fontPitch = 32
)

// fontRequest is struct console_font_op.
type fontRequest struct {
	op, flags, width, height, glyphs uint32
	data                             unsafe.Pointer
}

// charsRequest is struct unimapdesc.
type charsRequest struct {
	count   uint16
	entries unsafe.Pointer
}

// completeFont adds the drawings the font of the Linux console screen is
// lacks. blocks is whether the screen draws half blocks, as one that isn't a
// Linux console does with its own font. Where the font can't be changed, the
// screens leave out what needs them.
func completeFont(screen *os.File) (blocks, changed bool) {
	raw, err := screen.SyscallConn()
	if err != nil {
		return true, false
	}
	_ = raw.Control(func(fd uintptr) {
		chars, err := fontChars(fd)
		switch {
		case errors.Is(err, unix.ENOTTY), errors.Is(err, unix.EINVAL):
			blocks = true
			return
		case err != nil:
			return
		}
		blocks = halfBlocks(chars)
		if len(lacking(chars)) == 0 {
			return
		}
		f, err := readFont(fd)
		if err != nil {
			return
		}
		f.chars = chars
		added := f.add()
		if len(added) == 0 || writeFont(fd, f) != nil || setFontChars(fd, added) != nil {
			return
		}
		blocks, changed = halfBlocks(f.chars), true
	})
	return blocks, changed
}

func ioctl(fd, request uintptr, arg unsafe.Pointer) error {
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, fd, request, uintptr(arg)); errno != 0 {
		return errno
	}
	return nil
}

// fontChars reads which characters the console's font has.
func fontChars(fd uintptr) ([]charGlyph, error) {
	chars := make([]charGlyph, 1<<16-1)
	req := charsRequest{count: uint16(len(chars)), entries: unsafe.Pointer(&chars[0])}
	err := ioctl(fd, ioctlGetChars, unsafe.Pointer(&req))
	runtime.KeepAlive(chars)
	if err != nil {
		return nil, err
	}
	return chars[:req.count], nil
}

// setFontChars has the console draw characters with other glyphs.
func setFontChars(fd uintptr, chars []charGlyph) error {
	req := charsRequest{count: uint16(len(chars)), entries: unsafe.Pointer(&chars[0])}
	err := ioctl(fd, ioctlSetChars, unsafe.Pointer(&req))
	runtime.KeepAlive(chars)
	return err
}

// readFont reads the console's glyphs. The kernel hands out fonts of up to 32
// rows with 32 for each glyph, and taller ones with as many as asked for.
func readFont(fd uintptr) (*consoleFont, error) {
	pitch := fontPitch
	data := make([]byte, maxGlyphs*maxWidth/8*maxHeight)
	req := fontRequest{op: fontGet, width: maxWidth, height: fontPitch, glyphs: maxGlyphs, data: unsafe.Pointer(&data[0])}
	err := ioctl(fd, ioctlFont, unsafe.Pointer(&req))
	if errors.Is(err, unix.ENOSPC) {
		pitch = maxHeight
		req = fontRequest{op: fontGetTall, width: maxWidth, height: maxHeight, glyphs: maxGlyphs, data: unsafe.Pointer(&data[0])}
		err = ioctl(fd, ioctlFont, unsafe.Pointer(&req))
	}
	runtime.KeepAlive(data)
	if err != nil {
		return nil, err
	}
	f := &consoleFont{width: int(req.width), height: int(req.height)}
	row := (f.width + 7) / 8
	for i := range int(req.glyphs) {
		f.glyphs = append(f.glyphs, data[i*row*pitch:][:row*f.height])
	}
	return f, nil
}

// writeFont loads the font's glyphs into the console.
func writeFont(fd uintptr, f *consoleFont) error {
	req := fontRequest{op: fontSet, width: uint32(f.width), height: uint32(f.height), glyphs: uint32(len(f.glyphs))}
	pitch := fontPitch
	if f.height > fontPitch {
		req.op, pitch = fontSetTall, f.height
	}
	glyph := (f.width + 7) / 8 * pitch
	data := make([]byte, glyph*len(f.glyphs))
	for i, g := range f.glyphs {
		copy(data[i*glyph:], g)
	}
	req.data = unsafe.Pointer(&data[0])
	err := ioctl(fd, ioctlFont, unsafe.Pointer(&req))
	runtime.KeepAlive(data)
	return err
}
