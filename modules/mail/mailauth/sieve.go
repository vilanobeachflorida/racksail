package mailauth

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// A ManageSieve client (RFC 5804), which keeps the Sieve scripts of
// mailboxes on Cyrus: the filters and automatic replies people set in the
// panel go there as they would from a mail client.

// SieveClient is a connection to a ManageSieve server.
type SieveClient struct {
	conn net.Conn
	r    *bufio.Reader
}

// SieveScript is a script a mailbox has.
type SieveScript struct {
	Name   string `json:"name" doc:"The script's name"`
	Active bool   `json:"active,omitempty" doc:"Whether it is the script that runs"`
}

// DialSieve connects to a ManageSieve server that takes passwords without
// TLS, as Cyrus does on loopback for the tool.
func DialSieve(ctx context.Context, addr string) (*SieveClient, error) {
	d := net.Dialer{Timeout: 30 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	c := &SieveClient{conn: conn, r: bufio.NewReader(conn)}
	if _, err := c.response(); err != nil {
		conn.Close()
		return nil, err
	}
	return c, nil
}

// Close ends the connection.
func (c *SieveClient) Close() error {
	_ = c.command("LOGOUT")
	return c.conn.Close()
}

// Login signs in with SASL PLAIN, acting as authzid when it is set.
func (c *SieveClient) Login(authzid, authcid, password string) error {
	resp := base64.StdEncoding.EncodeToString([]byte(authzid + "\x00" + authcid + "\x00" + password))
	return c.command(`AUTHENTICATE "PLAIN" ` + sieveString(resp))
}

// List lists the scripts.
func (c *SieveClient) List() ([]SieveScript, error) {
	if err := c.send("LISTSCRIPTS"); err != nil {
		return nil, err
	}
	lines, err := c.response()
	if err != nil {
		return nil, err
	}
	var out []SieveScript
	for _, l := range lines {
		name, rest, ok := readSieveString(l)
		if !ok {
			continue
		}
		out = append(out, SieveScript{Name: name, Active: strings.EqualFold(strings.TrimSpace(rest), "ACTIVE")})
	}
	return out, nil
}

// Get returns a script.
func (c *SieveClient) Get(name string) (string, error) {
	if err := c.send("GETSCRIPT " + sieveString(name)); err != nil {
		return "", err
	}
	lines, err := c.response()
	if err != nil {
		return "", err
	}
	if len(lines) == 0 {
		return "", nil
	}
	return lines[0], nil
}

// Put stores a script, which the server checks first.
func (c *SieveClient) Put(name, script string) error {
	return c.command(fmt.Sprintf("PUTSCRIPT %s {%d+}\r\n%s", sieveString(name), len(script), script))
}

// Activate makes a script the active one; an empty name deactivates
// them all.
func (c *SieveClient) Activate(name string) error {
	return c.command("SETACTIVE " + sieveString(name))
}

// Delete removes a script.
func (c *SieveClient) Delete(name string) error {
	return c.command("DELETESCRIPT " + sieveString(name))
}

func (c *SieveClient) command(cmd string) error {
	if err := c.send(cmd); err != nil {
		return err
	}
	_, err := c.response()
	return err
}

func (c *SieveClient) send(cmd string) error {
	_ = c.conn.SetDeadline(time.Now().Add(2 * time.Minute))
	_, err := io.WriteString(c.conn, cmd+"\r\n")
	return err
}

// SieveError is a NO or BYE answer.
type SieveError struct{ Text string }

func (e *SieveError) Error() string { return "ManageSieve: " + e.Text }

// response reads lines up to OK, NO or BYE, returning the others, with
// literals read whole.
func (c *SieveClient) response() ([]string, error) {
	var out []string
	for {
		line, err := c.r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(line)
		switch {
		case upper == "OK" || strings.HasPrefix(upper, "OK "):
			return out, nil
		case strings.HasPrefix(upper, "NO") || strings.HasPrefix(upper, "BYE"):
			return nil, &SieveError{Text: clip(line)}
		}
		if n, ok := literalLength([]byte(line)); ok && strings.HasPrefix(line, "{") {
			if n > maxLiteral {
				return nil, fmt.Errorf("the ManageSieve server sent a literal of %d bytes", n)
			}
			buf := make([]byte, n)
			if _, err := io.ReadFull(c.r, buf); err != nil {
				return nil, err
			}
			out = append(out, string(buf))
			continue
		}
		out = append(out, line)
	}
}

// sieveString quotes a string for a ManageSieve command.
func sieveString(s string) string {
	if strings.ContainsAny(s, "\r\n\"\\") || needsLiteral(s) {
		return "{" + strconv.Itoa(len(s)) + "+}\r\n" + s
	}
	return `"` + s + `"`
}

// readSieveString reads a quoted string at the start of a line.
func readSieveString(line string) (string, string, bool) {
	if !strings.HasPrefix(line, `"`) {
		return "", "", false
	}
	var b strings.Builder
	for i := 1; i < len(line); i++ {
		switch line[i] {
		case '\\':
			if i+1 < len(line) {
				i++
				b.WriteByte(line[i])
			}
		case '"':
			return b.String(), line[i+1:], true
		default:
			b.WriteByte(line[i])
		}
	}
	return "", "", false
}
