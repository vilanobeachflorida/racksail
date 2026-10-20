package mailauth

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

// saslauthd's protocol, as Cyrus SASL's saslauthd client in Postfix and
// Cyrus IMAP speaks it: the client sends the login name, the password,
// the service and the realm, each as a two-byte length in network order
// followed by its bytes, and the server answers with "OK" or "NO" and a
// reason the same way. One request per connection.

// maxSASLField bounds each field a client sends.
const maxSASLField = 4096

// SASLRequest is one check a client asks for.
type SASLRequest struct {
	Login, Password, Service, Realm string
}

// User is the name to check: the login name, joined with the realm when
// the client split an address in two.
func (r SASLRequest) User() string {
	if r.Realm != "" && !strings.Contains(r.Login, "@") {
		return r.Login + "@" + r.Realm
	}
	return r.Login
}

// ReadSASLRequest reads a request.
func ReadSASLRequest(r io.Reader) (SASLRequest, error) {
	var fields [4]string
	for i := range fields {
		var n uint16
		if err := binary.Read(r, binary.BigEndian, &n); err != nil {
			return SASLRequest{}, fmt.Errorf("reading field %d: %w", i, err)
		}
		if n > maxSASLField {
			return SASLRequest{}, fmt.Errorf("field %d is %d bytes long", i, n)
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(r, buf); err != nil {
			return SASLRequest{}, fmt.Errorf("reading field %d: %w", i, err)
		}
		fields[i] = string(buf)
	}
	return SASLRequest{Login: fields[0], Password: fields[1], Service: fields[2], Realm: fields[3]}, nil
}

// WriteSASLRequest writes a request, as a client does.
func WriteSASLRequest(w io.Writer, r SASLRequest) error {
	for _, f := range []string{r.Login, r.Password, r.Service, r.Realm} {
		if len(f) > maxSASLField {
			return errors.New("a field is too long")
		}
		if err := writeCounted(w, f); err != nil {
			return err
		}
	}
	return nil
}

func writeCounted(w io.Writer, s string) error {
	b := make([]byte, 2, 2+len(s))
	binary.BigEndian.PutUint16(b, uint16(len(s)))
	_, err := w.Write(append(b, s...))
	return err
}

// ReadSASLAnswer reads the server's answer, as a client does.
func ReadSASLAnswer(r io.Reader) (bool, string, error) {
	var n uint16
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return false, "", err
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return false, "", err
	}
	answer := string(buf)
	return strings.HasPrefix(answer, "OK"), answer, nil
}

// serveSASL answers one connection, from a client that serves on.
func serveSASL(ctx context.Context, a *Authenticator, on Listener, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	req, err := ReadSASLRequest(bufio.NewReader(conn))
	if err != nil {
		return
	}
	answer := "NO authentication failed"
	if a.CheckOn(ctx, on, req.User(), req.Password, req.Service) {
		answer = "OK"
	}
	_ = writeCounted(conn, answer)
}
