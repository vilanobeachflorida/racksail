package notify

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// Why a notification couldn't be sent is said in plain words, with where
// to look and a code that says it in other languages, never as the network
// library put it.
func TestFailuresSayWhatToDo(t *testing.T) {
	dial := func(err error) error { return &net.OpError{Op: "dial", Net: "tcp", Err: err} }
	for _, c := range []struct {
		name  string
		err   error
		where string
		code  i18n.Code
		want  string
	}{
		{"a name that doesn't resolve", dial(&net.DNSError{Err: "no such host", Name: "hooks.example.com", IsNotFound: true}), inChannel, ErrUnresolved.Code,
			"hooks.example.com doesn't resolve to an address. Check the address in the channel's settings."},
		{"a refused connection", dial(&os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}), inRelay, ErrRefused.Code,
			"hooks.example.com refused the connection. Check that the service there is running, and the address and port in the mail relay's settings."},
		{"no answer", context.DeadlineExceeded, inChannel, ErrNoAnswer.Code,
			"hooks.example.com didn't answer in time. Check the address in the channel's settings, and that this server can reach it."},
		{"an untrusted certificate", x509.UnknownAuthorityError{}, inChannel, ErrUntrusted.Code,
			"hooks.example.com's certificate can't be trusted, so nothing was sent there. Check the address in the channel's settings, and that the service there has a valid certificate."},
		{"no route", dial(&os.SyscallError{Syscall: "connect", Err: syscall.EHOSTUNREACH}), inChannel, ErrUnreachable.Code,
			"hooks.example.com couldn't be reached: no route to host. Check the address in the channel's settings, and that this server can reach it."},
		{"an address that isn't public", dial(ErrNotPublic.New("address", "10.0.0.5")), inChannel, ErrNotPublic.Code,
			"10.0.0.5 isn't a public address, so notifications aren't sent there. To send them there, list its network under webhooks.allow_networks in racksail.toml."},
		{"anything else", errors.New("the bot token doesn't look like one @BotFather gives"), inChannel, ErrNotSent.Code,
			"It couldn't be sent: the bot token doesn't look like one @BotFather gives. Check the channel's settings."},
	} {
		got := problemOf(failure(c.err, "hooks.example.com", c.where), c.where)
		if got.Code != c.code || got.Message != c.want {
			t.Errorf("%s = %s %q, want %s %q", c.name, got.Code, got.Message, c.code, c.want)
		}
	}
}

// What a channel's receiver answered, and what reaching it found, comes
// back from sending in those words.
func TestSendingSaysWhatTheReceiverDid(t *testing.T) {
	ctx := context.Background()
	refuse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "invalid token", http.StatusUnauthorized)
	}))
	defer refuse.Close()
	silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer silent.Close()
	// A port nothing listens on any more.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + l.Addr().String() + "/"
	l.Close()
	local := Env{HTTP: Guard{Allow: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}.Client()}
	unresolved := Env{HTTP: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: network, Err: &net.DNSError{Err: "no such host", Name: "hooks.example.com", IsNotFound: true}}
		},
	}}}
	for _, c := range []struct {
		name   string
		env    Env
		target string
		code   i18n.Code
		want   string
	}{
		{"a refusal with words", local, refuse.URL, ErrTurnedDown.Code,
			"127.0.0.1 turned the notification down with 401 Unauthorized: invalid token. Check the channel's settings, such as its address and token."},
		{"a refusal without", local, silent.URL, ErrTurnedDown.Code,
			"127.0.0.1 turned the notification down with 502 Bad Gateway. Check the channel's settings, such as its address and token."},
		{"a closed port", local, closed, ErrRefused.Code,
			"127.0.0.1 refused the connection. Check that the service there is running, and the address and port in the channel's settings."},
		{"a name that doesn't resolve", unresolved, "https://hooks.example.com/notify", ErrUnresolved.Code,
			"hooks.example.com doesn't resolve to an address. Check the address in the channel's settings."},
		{"the server's own network", Env{}, refuse.URL, ErrNotPublic.Code,
			"127.0.0.1 isn't a public address, so notifications aren't sent there. To send them there, list its network under webhooks.allow_networks in racksail.toml."},
	} {
		got := problemOf(c.env.send(ctx, http.MethodPost, c.target, nil, map[string]string{"text": "hi"}), inChannel)
		if got.Code != c.code || got.Message != c.want {
			t.Errorf("%s = %s %q, want %s %q", c.name, got.Code, got.Message, c.code, c.want)
		}
		if strings.Contains(got.Message, "dial tcp") {
			t.Errorf("%s says what the network library did: %q", c.name, got.Message)
		}
	}
}
