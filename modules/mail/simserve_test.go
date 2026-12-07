package mail

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// While they run, the simulated server's Postfix and Cyrus answer on their
// ports as the real ones do, greeting with the mail server's name, so a
// check that they answer finds them; stopped, they don't.
func TestMailServersAnswerOnTheirPorts(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()
	host := e.mod.hostname(ctx, e.Store)
	if host == "" {
		t.Fatal("the mail server has no name")
	}
	// session says lines to what answers at address, as a client would,
	// and returns all it answered until it hung up.
	session := func(address string, lines ...string) string {
		t.Helper()
		conn, err := e.Machine.Connect(ctx, "tcp", address)
		if err != nil {
			t.Fatalf("%s: %v", address, err)
		}
		defer conn.Close()
		go func() {
			for _, line := range lines {
				if _, err := fmt.Fprint(conn, line+"\r\n"); err != nil {
					return
				}
			}
		}()
		out, _ := io.ReadAll(conn)
		return string(out)
	}

	smtp := "220 " + host + " ESMTP\r\n" +
		"250-" + host + "\r\n250-PIPELINING\r\n250-8BITMIME\r\n250 SMTPUTF8\r\n" +
		"502 5.5.2 Error: command not recognized\r\n" +
		"221 2.0.0 Bye\r\n"
	for _, address := range []string{"127.0.0.1:25", "203.0.113.10:25", "127.0.0.1:587"} {
		if got := session(address, "EHLO checker.example.net", "MAIL FROM:<jo@example.net>", "QUIT"); got != smtp {
			t.Errorf("Postfix at %s answers:\n%q\nnot:\n%q", address, got, smtp)
		}
	}
	imap := "* OK [CAPABILITY IMAP4rev1 LITERAL+ ID ENABLE] " + host + " Cyrus IMAP server ready\r\n" +
		"* CAPABILITY IMAP4rev1 LITERAL+ ID ENABLE\r\na1 OK Completed\r\n" +
		"a2 BAD Unrecognized command\r\n" +
		"* BYE LOGOUT received\r\na3 OK Completed\r\n"
	if got := session("127.0.0.1:143", "a1 CAPABILITY", "a2 SELECT INBOX", "a3 LOGOUT"); got != imap {
		t.Errorf("Cyrus answers:\n%q\nnot:\n%q", got, imap)
	}

	units := e.Machine.Backend().Units
	for unit, address := range map[string]string{"postfix.service": "127.0.0.1:25", "cyrus-imapd.service": "127.0.0.1:143"} {
		if err := units.Stop(ctx, unit); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Machine.Connect(ctx, "tcp", address); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("with %s stopped, %s answers: %v", unit, address, err)
		}
	}
}
