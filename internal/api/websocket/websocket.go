// Package websocket is the server's side of a WebSocket, as RFC 6455 has
// it, for the API's operations that keep a connection open both ways, such
// as a shell in a container or a console. A browser masks what it sends
// and expects the server not to; control frames are answered as they
// come, messages may come in fragments, and a client's message is bounded
// by MaxMessage. Only the panel's own pages may open one with a person's
// cookie: Upgrade refuses a browser on another origin.
package websocket

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// MessageType is what a message holds: text or binary data.
type MessageType byte

// Message types, as their frames' opcodes.
const (
	TextMessage   MessageType = 0x1
	BinaryMessage MessageType = 0x2
)

// Opcodes of the frames that aren't messages.
const (
	opContinuation = 0x0
	opClose        = 0x8
	opPing         = 0x9
	opPong         = 0xa
)

// MaxMessage bounds a message a client sends, in bytes.
const MaxMessage = 1 << 20

// Close codes of RFC 6455 the panel ends connections with.
const (
	CloseNormal    = 1000
	CloseGoingAway = 1001
	CloseError     = 1011
)

// writeTimeout bounds how long one frame may take to send.
const writeTimeout = 30 * time.Second

// guid is what RFC 6455 has a server add to the client's key.
const guid = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// ErrNotWebSocket is a request that doesn't ask for a WebSocket.
var ErrNotWebSocket = errors.New("the request doesn't ask for a WebSocket")

// IsRequest reports whether a request's headers ask to switch to a
// WebSocket.
func IsRequest(h http.Header) bool {
	return strings.EqualFold(h.Get("Upgrade"), "websocket") && headerHas(h, "Connection", "upgrade")
}

func headerHas(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// sameOrigin reports whether a browser's request comes from the panel's
// own pages, so other sites' pages can't open a connection with the
// person's cookie. Programs that send no Origin, such as the command line,
// pass.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

// Conn is a WebSocket connection. Writes may come from several goroutines;
// reads from one at a time.
type Conn struct {
	conn net.Conn
	r    *bufio.Reader
	w    *bufio.Writer
	mu   sync.Mutex
}

// Upgrade answers a WebSocket handshake and takes the connection over. A
// request it refuses is left for the caller to answer.
func Upgrade(w http.ResponseWriter, r *http.Request) (*Conn, error) {
	if !IsRequest(r.Header) {
		return nil, ErrNotWebSocket
	}
	if r.Header.Get("Sec-WebSocket-Version") != "13" {
		w.Header().Set("Sec-WebSocket-Version", "13")
		return nil, errors.New("only version 13 of the WebSocket protocol is spoken")
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	if raw, err := base64.StdEncoding.DecodeString(key); err != nil || len(raw) != 16 {
		return nil, errors.New("the WebSocket key isn't valid")
	}
	if !sameOrigin(r) {
		return nil, errors.New("the page asking for the WebSocket isn't the panel's")
	}
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return nil, err
	}
	// The server's deadlines for requests don't apply to a connection that
	// stays open; writes get deadlines of their own.
	_ = conn.SetDeadline(time.Time{})
	if _, err := rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + Accept(key) + "\r\n\r\n"); err != nil {
		conn.Close()
		return nil, err
	}
	if err := rw.Flush(); err != nil {
		conn.Close()
		return nil, err
	}
	return &Conn{conn: conn, r: rw.Reader, w: rw.Writer}, nil
}

// Accept is the Sec-WebSocket-Accept a server answers a client's key with.
func Accept(key string) string {
	sum := sha1.Sum([]byte(key + guid))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// writeFrame sends one frame, unmasked as a server does.
func (c *Conn) writeFrame(op byte, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	header := []byte{0x80 | op}
	switch n := len(payload); {
	case n < 126:
		header = append(header, byte(n))
	case n <= 0xffff:
		header = append(header, 126, byte(n>>8), byte(n))
	default:
		header = append(header, 127)
		header = binary.BigEndian.AppendUint64(header, uint64(n))
	}
	if c.conn != nil {
		_ = c.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	}
	if _, err := c.w.Write(header); err != nil {
		return err
	}
	if _, err := c.w.Write(payload); err != nil {
		return err
	}
	return c.w.Flush()
}

// WriteBinary sends a binary message.
func (c *Conn) WriteBinary(p []byte) error { return c.writeFrame(byte(BinaryMessage), p) }

// WriteText sends a text message.
func (c *Conn) WriteText(s string) error { return c.writeFrame(byte(TextMessage), []byte(s)) }

// Close says why the connection ends and closes it.
func (c *Conn) Close(code uint16, reason string) error {
	// A close frame's reason fits in 123 bytes, cut between characters.
	for len(reason) > 120 {
		_, size := utf8.DecodeLastRuneInString(reason)
		reason = reason[:len(reason)-size]
	}
	payload := binary.BigEndian.AppendUint16(nil, code)
	_ = c.writeFrame(opClose, append(payload, reason...))
	if c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

// ReadMessage reads the next text or binary message, answering pings and
// joining fragments. It returns io.EOF once the client closed.
func (c *Conn) ReadMessage() (MessageType, []byte, error) {
	var message []byte
	var kind MessageType
	for {
		fin, op, payload, err := c.readFrame()
		if err != nil {
			return 0, nil, err
		}
		switch op {
		case opPing:
			if err := c.writeFrame(opPong, payload); err != nil {
				return 0, nil, err
			}
			continue
		case opPong:
			continue
		case opClose:
			_ = c.writeFrame(opClose, payload)
			return 0, nil, io.EOF
		case byte(TextMessage), byte(BinaryMessage):
			if kind != 0 {
				return 0, nil, errors.New("a message started before the last one ended")
			}
			kind = MessageType(op)
		case opContinuation:
			if kind == 0 {
				return 0, nil, errors.New("a fragment came without its message")
			}
		default:
			return 0, nil, fmt.Errorf("the WebSocket opcode %d isn't known", op)
		}
		if len(message)+len(payload) > MaxMessage {
			return 0, nil, errors.New("the message is too large")
		}
		message = append(message, payload...)
		if fin {
			return kind, message, nil
		}
	}
}

// readFrame reads one frame, which a client must mask.
func (c *Conn) readFrame() (bool, byte, []byte, error) {
	var head [2]byte
	if _, err := io.ReadFull(c.r, head[:]); err != nil {
		return false, 0, nil, err
	}
	fin, op := head[0]&0x80 != 0, head[0]&0x0f
	if head[0]&0x70 != 0 {
		return false, 0, nil, errors.New("the frame uses extensions that weren't agreed")
	}
	if head[1]&0x80 == 0 {
		return false, 0, nil, errors.New("a client's frame must be masked")
	}
	n := uint64(head[1] & 0x7f)
	switch n {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.r, ext[:]); err != nil {
			return false, 0, nil, err
		}
		n = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.r, ext[:]); err != nil {
			return false, 0, nil, err
		}
		n = binary.BigEndian.Uint64(ext[:])
	}
	if n > MaxMessage || op >= opClose && n > 125 {
		return false, 0, nil, errors.New("the frame is too large")
	}
	if op >= opClose && !fin {
		return false, 0, nil, errors.New("a control frame came in fragments")
	}
	var mask [4]byte
	if _, err := io.ReadFull(c.r, mask[:]); err != nil {
		return false, 0, nil, err
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(c.r, payload); err != nil {
		return false, 0, nil, err
	}
	for i := range payload {
		payload[i] ^= mask[i%4]
	}
	return fin, op, payload, nil
}
