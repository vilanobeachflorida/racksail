package containers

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

// A WebSocket as RFC 6455 has it, the server's side: enough for a
// terminal, which sends small text messages and gets its output back as
// binary messages. Browsers mask what they send and expect the server not
// to; control frames are answered, and messages may come in fragments.

// WebSocket opcodes.
const (
	opContinuation = 0x0
	opText         = 0x1
	opBinary       = 0x2
	opClose        = 0x8
	opPing         = 0x9
	opPong         = 0xa
)

// maxMessage bounds a message a client sends.
const maxMessage = 1 << 20

// websocketGUID is what RFC 6455 has a server add to the client's key.
const websocketGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// errNotWebSocket is a request that doesn't ask for a WebSocket.
var errNotWebSocket = errors.New("the request doesn't ask for a WebSocket")

// isWebSocket reports whether a request asks to switch to a WebSocket.
func isWebSocket(h http.Header) bool {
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
// own pages: other sites' pages can't open the console with the person's
// cookie. Programs that send no Origin, such as the command line, pass.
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

// wsConn is a WebSocket connection, safe to write to from several
// goroutines.
type wsConn struct {
	conn net.Conn
	rw   *bufio.ReadWriter
	mu   sync.Mutex
}

// upgrade answers a WebSocket handshake and takes the connection over.
func upgrade(w http.ResponseWriter, r *http.Request) (*wsConn, error) {
	if !isWebSocket(r.Header) {
		return nil, errNotWebSocket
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
	// The server's deadlines for requests don't apply to a terminal that
	// stays open; writes get deadlines of their own.
	_ = conn.SetDeadline(time.Time{})
	sum := sha1.Sum([]byte(key + websocketGUID))
	accept := base64.StdEncoding.EncodeToString(sum[:])
	if _, err := rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + accept + "\r\n\r\n"); err != nil {
		conn.Close()
		return nil, err
	}
	if err := rw.Flush(); err != nil {
		conn.Close()
		return nil, err
	}
	return &wsConn{conn: conn, rw: rw}, nil
}

// writeFrame sends one frame, unmasked as a server does.
func (c *wsConn) writeFrame(op byte, payload []byte) error {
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
	_ = c.conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
	if _, err := c.rw.Write(header); err != nil {
		return err
	}
	if _, err := c.rw.Write(payload); err != nil {
		return err
	}
	return c.rw.Flush()
}

// WriteBinary sends a binary message.
func (c *wsConn) WriteBinary(p []byte) error { return c.writeFrame(opBinary, p) }

// WriteText sends a text message.
func (c *wsConn) WriteText(s string) error { return c.writeFrame(opText, []byte(s)) }

// Close says why the connection ends and closes it.
func (c *wsConn) Close(code uint16, reason string) error {
	// A close frame's reason fits in 123 bytes, cut between characters.
	for len(reason) > 120 {
		_, size := utf8.DecodeLastRuneInString(reason)
		reason = reason[:len(reason)-size]
	}
	payload := binary.BigEndian.AppendUint16(nil, code)
	_ = c.writeFrame(opClose, append(payload, reason...))
	return c.conn.Close()
}

// ReadMessage reads the next text or binary message, answering pings and
// following fragments. It returns io.EOF once the client closed.
func (c *wsConn) ReadMessage() (byte, []byte, error) {
	var message []byte
	var kind byte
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
		case opText, opBinary:
			if kind != 0 {
				return 0, nil, errors.New("a message started before the last one ended")
			}
			kind = op
		case opContinuation:
			if kind == 0 {
				return 0, nil, errors.New("a fragment came without its message")
			}
		default:
			return 0, nil, fmt.Errorf("the WebSocket opcode %d isn't known", op)
		}
		if len(message)+len(payload) > maxMessage {
			return 0, nil, errors.New("the message is too large")
		}
		message = append(message, payload...)
		if fin {
			return kind, message, nil
		}
	}
}

// readFrame reads one frame, which a client must mask.
func (c *wsConn) readFrame() (bool, byte, []byte, error) {
	var head [2]byte
	if _, err := io.ReadFull(c.rw, head[:]); err != nil {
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
		if _, err := io.ReadFull(c.rw, ext[:]); err != nil {
			return false, 0, nil, err
		}
		n = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.rw, ext[:]); err != nil {
			return false, 0, nil, err
		}
		n = binary.BigEndian.Uint64(ext[:])
	}
	if n > maxMessage || op >= opClose && n > 125 {
		return false, 0, nil, errors.New("the frame is too large")
	}
	var mask [4]byte
	if _, err := io.ReadFull(c.rw, mask[:]); err != nil {
		return false, 0, nil, err
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(c.rw, payload); err != nil {
		return false, 0, nil, err
	}
	for i := range payload {
		payload[i] ^= mask[i%4]
	}
	return fin, op, payload, nil
}
