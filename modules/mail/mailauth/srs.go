package mailauth

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strings"
	"time"
)

// The Sender Rewriting Scheme, as libsrs2 and postsrsd write it, so mail
// forwarded elsewhere passes the SPF checks of where it goes and bounces
// still find their way back:
//
//	SRS0=HHHH=TT=example.org=jo@srs.example.net
//	SRS1=HHHH=forwarder.example=SRS0-part@srs.example.net
//
// HHHH signs the rest with a secret of the server's, so nobody can use the
// server to send bounces wherever they like, and TT is the day it was
// made, so old addresses stop working.

const (
	srsHashLength = 4
	// srsMaxAge is how long a rewritten address is accepted back.
	srsMaxAge = 21
	// srsTimePrecision is a day; TT counts days modulo 1024.
	srsTimeSlots  = 1024
	srsTimeBase32 = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
)

// ErrSRS says a rewritten address isn't valid: unsigned, signed with
// another secret, or too old.
var ErrSRS = errors.New("the address isn't one this server rewrote, or it is too old")

// SRS rewrites and restores senders with the server's secrets.
type SRS struct {
	// Domain is where rewritten addresses point, the server's own.
	Domain string
	// Secrets sign: the first new addresses, every one of them those that
	// come back.
	Secrets []string
	// Now is the clock; time.Now when nil.
	Now func() time.Time
}

func (s SRS) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func srsTimestamp(t time.Time) string {
	days := t.Unix() / 86400 % srsTimeSlots
	return string([]byte{srsTimeBase32[days>>5&31], srsTimeBase32[days&31]})
}

func srsHash(secret string, parts ...string) string {
	m := hmac.New(sha1.New, []byte(secret))
	for _, p := range parts {
		m.Write([]byte(strings.ToLower(p)))
	}
	return base64.StdEncoding.EncodeToString(m.Sum(nil))[:srsHashLength]
}

// Forward rewrites a sender so mail can be forwarded from this server.
// ok is false for senders that keep their address: empty ones, bounces,
// and senders at the server's own domain.
func (s SRS) Forward(sender string) (string, bool) {
	if len(s.Secrets) == 0 || sender == "" {
		return "", false
	}
	at := strings.LastIndexByte(sender, '@')
	if at <= 0 || at == len(sender)-1 {
		return "", false
	}
	local, domain := sender[:at], sender[at+1:]
	if strings.EqualFold(domain, s.Domain) {
		return "", false
	}
	secret := s.Secrets[0]
	upper := strings.ToUpper(local)
	switch {
	case strings.HasPrefix(upper, "SRS0") && len(local) > 4 && isSRSSeparator(local[4]):
		// A second forward points back at the server that rewrote it first.
		first := local[5:]
		hash := srsHash(secret, domain, first)
		return "SRS1=" + hash + "=" + domain + "==" + first + "@" + s.Domain, true
	case strings.HasPrefix(upper, "SRS1") && len(local) > 4 && isSRSSeparator(local[4]):
		// Keep the first forwarder; only the signature becomes ours.
		parts := strings.SplitN(local[5:], "=", 3)
		if len(parts) < 3 {
			return "", false
		}
		hash := srsHash(secret, parts[1], strings.TrimPrefix(parts[2], "="))
		return "SRS1=" + hash + "=" + parts[1] + "==" + strings.TrimPrefix(parts[2], "=") + "@" + s.Domain, true
	}
	ts := srsTimestamp(s.now())
	hash := srsHash(secret, ts, domain, local)
	return "SRS0=" + hash + "=" + ts + "=" + domain + "=" + local + "@" + s.Domain, true
}

// Resend rewrites the sender of mail the server passes on that someone
// else wrote: mail from other servers, and what mailboxes' filters
// redirect. Senders at the server's own domains are rewritten too, since
// anyone could have claimed them, so nothing passed on passes SPF as a
// domain the server hosts. Only the empty sender, and senders the server
// rewrote already, keep their address.
func (s SRS) Resend(sender string) (string, bool) {
	at := strings.LastIndexByte(sender, '@')
	if len(s.Secrets) == 0 || at <= 0 || at == len(sender)-1 {
		return "", false
	}
	local, domain := sender[:at], sender[at+1:]
	if !strings.EqualFold(domain, s.Domain) {
		return s.Forward(sender)
	}
	if isSRS(local) {
		return "", false
	}
	ts := srsTimestamp(s.now())
	hash := srsHash(s.Secrets[0], ts, domain, local)
	return "SRS0=" + hash + "=" + ts + "=" + domain + "=" + local + "@" + s.Domain, true
}

// isSRS reports whether a local part is a rewritten sender's.
func isSRS(local string) bool {
	upper := strings.ToUpper(local)
	return len(local) > 4 && (strings.HasPrefix(upper, "SRS0") || strings.HasPrefix(upper, "SRS1")) && isSRSSeparator(local[4])
}

func isSRSSeparator(c byte) bool { return c == '=' || c == '+' || c == '-' }

// Reverse restores the address a bounce to a rewritten sender is for. ok
// is false for addresses that aren't rewritten ones; err is ErrSRS for
// rewritten ones that don't check out.
func (s SRS) Reverse(address string) (string, bool, error) {
	at := strings.LastIndexByte(address, '@')
	if at <= 0 || !strings.EqualFold(address[at+1:], s.Domain) {
		return "", false, nil
	}
	local := address[:at]
	upper := strings.ToUpper(local)
	switch {
	case strings.HasPrefix(upper, "SRS0") && len(local) > 4 && isSRSSeparator(local[4]):
		parts := strings.SplitN(local[5:], "=", 4)
		if len(parts) != 4 || len(parts[0]) != srsHashLength || len(parts[1]) != 2 || parts[2] == "" || parts[3] == "" {
			return "", true, ErrSRS
		}
		hash, ts, domain, orig := parts[0], parts[1], parts[2], parts[3]
		if !s.validHash(hash, ts, domain, orig) || !s.fresh(ts) {
			return "", true, ErrSRS
		}
		return orig + "@" + domain, true, nil
	case strings.HasPrefix(upper, "SRS1") && len(local) > 4 && isSRSSeparator(local[4]):
		parts := strings.SplitN(local[5:], "=", 3)
		if len(parts) != 3 || len(parts[0]) != srsHashLength || parts[1] == "" {
			return "", true, ErrSRS
		}
		hash, forwarder, rest := parts[0], parts[1], strings.TrimPrefix(parts[2], "=")
		if !s.validHash(hash, forwarder, rest) {
			return "", true, ErrSRS
		}
		return "SRS0=" + rest + "@" + forwarder, true, nil
	}
	return "", false, nil
}

func (s SRS) validHash(hash string, parts ...string) bool {
	for _, secret := range s.Secrets {
		if subtle.ConstantTimeCompare([]byte(strings.ToLower(srsHash(secret, parts...))), []byte(strings.ToLower(hash))) == 1 {
			return true
		}
	}
	return false
}

// fresh reports whether a timestamp is within srsMaxAge days of today.
func (s SRS) fresh(ts string) bool {
	ts = strings.ToUpper(ts)
	hi, lo := strings.IndexByte(srsTimeBase32, ts[0]), strings.IndexByte(srsTimeBase32, ts[1])
	if hi < 0 || lo < 0 {
		return false
	}
	then := hi<<5 | lo
	today := int(s.now().Unix() / 86400 % srsTimeSlots)
	age := (today - then + srsTimeSlots) % srsTimeSlots
	return age <= srsMaxAge
}
