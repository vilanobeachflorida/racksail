package websocket

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// clientFrame is a frame as a browser sends it, masked.
func clientFrame(fin bool, op byte, payload []byte) []byte {
	b := byte(op)
	if fin {
		b |= 0x80
	}
	frame := []byte{b}
	switch n := len(payload); {
	case n < 126:
		frame = append(frame, 0x80|byte(n))
	case n <= 0xffff:
		frame = append(frame, 0x80|126, byte(n>>8), byte(n))
	default:
		frame = append(frame, 0x80|127)
		frame = binary.BigEndian.AppendUint64(frame, uint64(n))
	}
	mask := []byte{7, 1, 9, 3}
	frame = append(frame, mask...)
	for i, c := range payload {
		frame = append(frame, c^mask[i%4])
	}
	return frame
}

// pipe is a connection reading what a client sent, and keeping what the
// server wrote.
func pipe(sent ...[]byte) (*Conn, *bytes.Buffer) {
	var out bytes.Buffer
	return &Conn{r: bufio.NewReader(bytes.NewReader(bytes.Join(sent, nil))), w: bufio.NewWriter(&out)}, &out
}

func TestMessagesAreRead(t *testing.T) {
	big := bytes.Repeat([]byte("x"), 70000)
	c, out := pipe(
		clientFrame(true, byte(TextMessage), []byte(`{"type":"input"}`)),
		clientFrame(true, opPing, []byte("beat")),
		clientFrame(false, byte(BinaryMessage), []byte("ab")),
		clientFrame(false, opContinuation, []byte("cd")),
		clientFrame(true, opContinuation, []byte("ef")),
		clientFrame(true, byte(BinaryMessage), big),
		clientFrame(true, opClose, []byte{0x03, 0xe8}),
	)
	kind, msg, err := c.ReadMessage()
	if err != nil || kind != TextMessage || string(msg) != `{"type":"input"}` {
		t.Fatalf("text: %d %q %v", kind, msg, err)
	}
	kind, msg, err = c.ReadMessage()
	if err != nil || kind != BinaryMessage || string(msg) != "abcdef" {
		t.Fatalf("fragments: %d %q %v", kind, msg, err)
	}
	// The ping came between the messages and was answered.
	if !bytes.HasPrefix(out.Bytes(), []byte{0x80 | opPong, 4, 'b', 'e', 'a', 't'}) {
		t.Errorf("the pong: %v", out.Bytes())
	}
	if _, msg, err = c.ReadMessage(); err != nil || len(msg) != len(big) {
		t.Fatalf("a long message: %d %v", len(msg), err)
	}
	if _, _, err := c.ReadMessage(); !errors.Is(err, io.EOF) {
		t.Errorf("after the close: %v", err)
	}
}

func TestBadFramesAreRefused(t *testing.T) {
	unmasked := []byte{0x81, 2, 'h', 'i'}
	for name, frames := range map[string][][]byte{
		"unmasked":                 {unmasked},
		"with extensions":          {append([]byte{0xc1}, clientFrame(true, byte(TextMessage), []byte("hi"))[1:]...)},
		"too large":                {clientFrame(true, byte(BinaryMessage), make([]byte, MaxMessage+1))},
		"a long control frame":     {clientFrame(true, opPing, make([]byte, 126))},
		"a fragmented control":     {clientFrame(false, opPing, []byte("x"))},
		"a continuation alone":     {clientFrame(true, opContinuation, []byte("x"))},
		"a message within another": {clientFrame(false, byte(TextMessage), []byte("a")), clientFrame(true, byte(TextMessage), []byte("b"))},
		"an unknown opcode":        {clientFrame(true, 0x3, []byte("x"))},
		"too long in fragments":    {clientFrame(false, byte(BinaryMessage), make([]byte, MaxMessage)), clientFrame(true, opContinuation, []byte("x"))},
		"cut short":                {clientFrame(true, byte(TextMessage), []byte("hello"))[:5]},
	} {
		c, _ := pipe(frames...)
		if _, _, err := c.ReadMessage(); err == nil || errors.Is(err, io.EOF) && name != "cut short" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestFramesAreWrittenUnmasked(t *testing.T) {
	for _, n := range []int{0, 125, 126, 65535, 65536} {
		c, out := pipe()
		if err := c.WriteBinary(make([]byte, n)); err != nil {
			t.Fatal(err)
		}
		b := out.Bytes()
		if b[0] != 0x80|byte(BinaryMessage) || b[1]&0x80 != 0 {
			t.Fatalf("%d bytes: header %v", n, b[:2])
		}
		head := 2
		switch {
		case n >= 65536:
			head += 8
		case n >= 126:
			head += 2
		}
		if len(b) != head+n {
			t.Errorf("%d bytes made a frame of %d", n, len(b))
		}
	}
	c, out := pipe()
	if err := c.Close(CloseError, strings.Repeat("é", 100)); err != nil {
		t.Fatal(err)
	}
	b := out.Bytes()
	if b[0] != 0x80|opClose || int(b[1]) > 125 || binary.BigEndian.Uint16(b[2:4]) != CloseError {
		t.Errorf("the close frame: %v", b[:4])
	}
}

func TestUpgrade(t *testing.T) {
	opened := make(chan *Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Upgrade(w, r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		opened <- c
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	dial := func(t *testing.T, headers string) (*http.Response, net.Conn, *bufio.Reader) {
		t.Helper()
		conn, err := net.Dial("tcp", u.Host)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: "+u.Host+"\r\n"+headers+"\r\n"); err != nil {
			t.Fatal(err)
		}
		r := bufio.NewReader(conn)
		resp, err := http.ReadResponse(r, nil)
		if err != nil {
			t.Fatal(err)
		}
		return resp, conn, r
	}
	key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	upgrade := "Upgrade: websocket\r\nConnection: keep-alive, Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: " + key + "\r\n"
	resp, conn, r := dial(t, upgrade+"Origin: http://"+u.Host+"\r\n")
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Sec-WebSocket-Accept") != Accept(key) {
		t.Fatalf("the handshake: %d %v", resp.StatusCode, resp.Header)
	}
	server := <-opened
	if _, err := conn.Write(clientFrame(true, byte(TextMessage), []byte("hello"))); err != nil {
		t.Fatal(err)
	}
	if kind, msg, err := server.ReadMessage(); err != nil || kind != TextMessage || string(msg) != "hello" {
		t.Fatalf("the server read %d %q %v", kind, msg, err)
	}
	if err := server.WriteText("back"); err != nil {
		t.Fatal(err)
	}
	var head [2]byte
	if _, err := io.ReadFull(r, head[:]); err != nil || head[0] != 0x81 || head[1] != 4 {
		t.Fatalf("the client read %v %v", head, err)
	}
	server.Close(CloseNormal, "")
	for name, headers := range map[string]string{
		"another site's page": upgrade + "Origin: https://evil.example\r\n",
		"another version":     strings.Replace(upgrade, "Version: 13", "Version: 8", 1),
		"a bad key":           strings.Replace(upgrade, key, "short", 1),
		"no upgrade":          "Sec-WebSocket-Version: 13\r\n",
	} {
		if resp, _, _ := dial(t, headers); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d", name, resp.StatusCode)
		}
	}
	if IsRequest(http.Header{"Upgrade": {"websocket"}}) {
		t.Error("an upgrade without Connection: Upgrade is one")
	}
}

func FuzzReadMessage(f *testing.F) {
	f.Add(clientFrame(true, byte(TextMessage), []byte(`{"type":"resize","cols":80,"rows":24}`)))
	f.Add(append(clientFrame(false, byte(BinaryMessage), []byte("ab")), clientFrame(true, opContinuation, []byte("c"))...))
	f.Add(append(clientFrame(true, opPing, []byte("p")), clientFrame(true, opClose, nil)...))
	f.Add([]byte{0x81, 0xfe, 0xff, 0xff, 1, 2, 3, 4})
	f.Add([]byte{0x82, 0xff, 0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, data []byte) {
		c, _ := pipe(data)
		for range 16 {
			kind, msg, err := c.ReadMessage()
			if err != nil {
				return
			}
			if kind != TextMessage && kind != BinaryMessage || len(msg) > MaxMessage {
				t.Fatalf("read %d with %d bytes", kind, len(msg))
			}
		}
	})
}
