package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"time"
)

// bansScript gives the server a guest, a network namespace with an address
// of its own, which guesses passwords at the panel over one connection until
// the firewall bans it. It prints what becomes of the connections that are
// open then, as a guestFate. The guest's sockets are made in its namespace
// and used from the server's.
const bansScript = `exec python3 - <<'EOF'
import http.client, json, os, socket, ssl, subprocess, sys, time

SERVER, GUEST, NAMESPACE = "198.18.77.1", "198.18.77.2", "racksail-guest"
fate = {"guesses": []}


def run(*args):
    return subprocess.run(args, check=True, text=True, stdout=subprocess.PIPE).stdout


def as_guest(do, *args):
    os.setns(there, os.CLONE_NEWNET)
    try:
        return do(*args)
    finally:
        os.setns(here, os.CLONE_NEWNET)


def asked(ask, answer):
    """What comes back: an answer, the end of the connection or nothing."""
    try:
        ask()
        return "answered" if answer() else "closed"
    except TimeoutError:
        return "silent"
    except (OSError, http.client.HTTPException) as e:
        return "failed: %r" % e


def connects():
    def greeting():
        with as_guest(socket.create_connection, (SERVER, 22), 5) as new:
            return new.recv(64)
    return asked(lambda: None, greeting)


run("ip", "netns", "add", NAMESPACE)
try:
    run("ip", "link", "add", "rsguest0", "type", "veth", "peer", "name", "rsguest1", "netns", NAMESPACE)
    run("ip", "address", "add", SERVER + "/30", "dev", "rsguest0")
    run("ip", "link", "set", "rsguest0", "up")
    run("ip", "-n", NAMESPACE, "address", "add", GUEST + "/30", "dev", "rsguest1")
    run("ip", "-n", NAMESPACE, "link", "set", "rsguest1", "up")
    here = os.open("/proc/self/ns/net", os.O_RDONLY)
    there = os.open("/run/netns/" + NAMESPACE, os.O_RDONLY)

    shell = as_guest(socket.create_connection, (SERVER, 22), 20)
    if not shell.recv(256).startswith(b"SSH-2.0-"):
        sys.exit("the guest doesn't reach SSH")
    listener = as_guest(socket.create_server, (GUEST, 7))
    own = socket.create_connection((GUEST, 7), 20)
    own_end = listener.accept()[0]

    anyone = ssl.create_default_context()
    anyone.check_hostname, anyone.verify_mode = False, ssl.CERT_NONE
    panel = http.client.HTTPSConnection(SERVER, 8443, timeout=30, context=anyone)
    as_guest(panel.connect)
    # What is asked never goes over another connection than this one.
    panel.auto_open = 0

    def guess():
        body = json.dumps({"username": "guest-%d" % len(fate["guesses"]), "password": "not the password"})
        panel.request("POST", "/api/v1/auth/sign-in", body, {"Content-Type": "application/json"})

    def refusal():
        answer = panel.getresponse()
        answer.read()
        return answer.status

    for _ in range(10):
        guess()
        fate["guesses"].append(refusal())
    until = time.monotonic() + 60
    while GUEST not in run("nft", "list", "set", "inet", "racksail", "ban_panel_v4"):
        if time.monotonic() > until:
            sys.exit("the firewall bans nobody after the answers %s" % fate["guesses"])
        time.sleep(0.2)

    for s in (panel.sock, shell, own, own_end):
        s.settimeout(5)
    fate["panel"] = asked(guess, refusal)
    fate["ssh"] = asked(lambda: shell.sendall(b"SSH-2.0-guest\r\n"), lambda: shell.recv(1))
    fate["new"] = connects()
    # The server's own connection has to go on both ways.
    fate["own"] = asked(lambda: own.sendall(b"?"), lambda: own_end.recv(1) and (own_end.sendall(b"!") or own.recv(1)))
    run("nft", "delete", "element", "inet", "racksail", "ban_panel_v4", "{ %s }" % GUEST)
    fate["lifted"] = connects()
finally:
    subprocess.run(["ip", "link", "del", "rsguest0"])
    subprocess.run(["ip", "netns", "del", NAMESPACE])
print(json.dumps(fate))
EOF
`

// guestFate is what became of a guest that guessed passwords at the panel,
// and of its connections once the firewall banned it: each is answered,
// silent, closed, or failed with an error.
type guestFate struct {
	// Guesses are the statuses the panel answered the guesses with.
	Guesses []int
	// Panel is the connection the guesses went over, and SSH another that
	// was open. Own is one the server had opened to the guest, and New one
	// the guest opens while it is banned. Lifted is one it opens once the
	// ban is lifted.
	Panel, SSH, Own, New, Lifted string
}

// wrong says what the ban didn't do as it should; nil when it did it all.
func (f guestFate) wrong() error {
	var errs []error
	if len(f.Guesses) != 10 || slices.ContainsFunc(f.Guesses, func(status int) bool { return status != http.StatusUnauthorized }) {
		errs = append(errs, fmt.Errorf("the panel answered ten wrong passwords with %v", f.Guesses))
	}
	for _, c := range []struct{ what, is, want string }{
		{"the connection the passwords were guessed over", f.Panel, "silent"},
		{"another connection that was open", f.SSH, "silent"},
		{"a new connection", f.New, "silent"},
		{"a connection the server had opened itself", f.Own, "answered"},
		{"a connection once the ban was lifted", f.Lifted, "answered"},
	} {
		if c.is != c.want {
			errs = append(errs, fmt.Errorf("%s is %q, not %s", c.what, c.is, c.want))
		}
	}
	return errors.Join(errs...)
}

// checkBans has a guest on the server guess passwords at the panel, and
// checks that the firewall bans it, cuts off the connections it has open and
// takes no new ones until the ban is lifted, and that the server's own
// connection to the guest goes on.
func checkBans(ctx context.Context, s SSH, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	log.Print("guessing passwords at the panel until the firewall bans the guest who does")
	out, err := s.Script(ctx, bansScript)
	if err != nil {
		return fmt.Errorf("guessing passwords at the panel: %w: %s", err, bytes.TrimSpace(out))
	}
	lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	var fate guestFate
	if err := json.Unmarshal(lines[len(lines)-1], &fate); err != nil {
		return fmt.Errorf("guessing passwords at the panel: %w: %s", err, bytes.TrimSpace(out))
	}
	if err := fate.wrong(); err != nil {
		return fmt.Errorf("once the firewall bans an address: %w", err)
	}
	log.Print("the firewall bans who guesses passwords, and cuts off the connections they have open")
	return nil
}
