package notify

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"strings"
	"syscall"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// Where the address a notification failed to reach is set: in the
// channel's settings, or for email in the mail relay's.
const (
	inChannel = "channel"
	inRelay   = "relay"
)

// settingsOf names those settings in the messages below.
const settingsOf = "{where, select, relay {the mail relay's settings} other {the channel's settings}}"

// Sending fails in ways people can do something about. Each failure says
// what happened and where to look, in plain words and with a code that says
// it in the person's language, rather than what the network library said.
var (
	ErrUnresolved   = i18n.Define("notify.unresolved", http.StatusBadGateway, "{host} doesn't resolve to an address. Check the address in "+settingsOf+".")
	ErrRefused      = i18n.Define("notify.refused", http.StatusBadGateway, "{host} refused the connection. Check that the service there is running, and the address and port in "+settingsOf+".")
	ErrNoAnswer     = i18n.Define("notify.no_answer", http.StatusGatewayTimeout, "{host} didn't answer in time. Check the address in "+settingsOf+", and that this server can reach it.")
	ErrUntrusted    = i18n.Define("notify.untrusted", http.StatusBadGateway, "{host}'s certificate can't be trusted, so nothing was sent there. Check the address in "+settingsOf+", and that the service there has a valid certificate.")
	ErrUnreachable  = i18n.Define("notify.unreachable", http.StatusBadGateway, "{host} couldn't be reached: {reason}. Check the address in "+settingsOf+", and that this server can reach it.")
	ErrTurnedDown   = i18n.Define("notify.turned_down", http.StatusBadGateway, "{host} turned the notification down with {status}{said, select, yes {: {answer}} other {}}. Check the channel's settings, such as its address and token.")
	ErrNotPublic    = i18n.Define("notify.not_public", http.StatusBadGateway, "{address} isn't a public address, so notifications aren't sent there. To send them there, list its network under webhooks.allow_networks in racksail.toml.")
	ErrNotSent      = i18n.Define("notify.not_sent", http.StatusBadGateway, "It couldn't be sent: {reason}. Check "+settingsOf+".")
	ErrChannelGone  = i18n.Define("notify.channel_gone", http.StatusGone, "The channel was deleted before the notification went out.")
	ErrChannelOff   = i18n.Define("notify.channel_off", http.StatusConflict, "The channel is paused. Resume it to send notifications through it again.")
	ErrNoEmail      = i18n.Define("notify.no_email", http.StatusConflict, "The person it was for has no email address any more.")
	ErrSendingFails = i18n.Define("notify.sending_fails", http.StatusBadGateway, "The last {count} notifications couldn't be sent: {reason}")
)

// failure says why reaching host failed, as people can act on it, or
// returns err as it is when it isn't about reaching host. where says
// whose settings hold host: inChannel or inRelay.
func failure(err error, host, where string) error {
	var coded *i18n.Error
	var dnsErr *net.DNSError
	var netErr net.Error
	var opErr *net.OpError
	var unknown x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var hostname x509.HostnameError
	var verify *tls.CertificateVerificationError
	switch {
	case errors.As(err, &coded) && coded.Code != i18n.ErrInternal.Code:
		return coded
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		return ErrUnresolved.Wrap(err, "host", host, "where", where)
	case errors.As(err, &dnsErr):
		return ErrUnreachable.Wrap(err, "host", host, "where", where, "reason", "its name couldn't be looked up")
	case errors.Is(err, syscall.ECONNREFUSED):
		return ErrRefused.Wrap(err, "host", host, "where", where)
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return ErrNoAnswer.Wrap(err, "host", host, "where", where)
	case errors.As(err, &unknown), errors.As(err, &invalid), errors.As(err, &hostname), errors.As(err, &verify):
		return ErrUntrusted.Wrap(err, "host", host, "where", where)
	case errors.As(err, &opErr):
		return ErrUnreachable.Wrap(err, "host", host, "where", where, "reason", innermost(err))
	}
	return err
}

// innermost is what the deepest error err wraps says, such as "no route
// to host" for a connection that couldn't be made.
func innermost(err error) string {
	for {
		next := errors.Unwrap(err)
		if next == nil {
			return err.Error()
		}
		err = next
	}
}

// problemOf is why sending failed, as people read it: the error's own
// words when it has a code, or else that it couldn't be sent and why,
// with where to look.
func problemOf(err error, where string) *i18n.Error {
	if e := i18n.From(err); e.Code != i18n.ErrInternal.Code {
		return e
	}
	return ErrNotSent.New("reason", strings.TrimSuffix(err.Error(), "."), "where", where)
}
