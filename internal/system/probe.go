package system

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Probe asks the world about the machine from the machine itself: names
// looked up through its own resolver, which DNS blocklists answer where
// public resolvers are refused, and connections opened from its addresses,
// such as to another mail server's port 25.
type Probe interface {
	// LookupAddr returns the names the address's PTR records give. An
	// address without any is ErrNotFound.
	LookupAddr(ctx context.Context, addr netip.Addr) ([]string, error)
	// LookupIP returns the addresses a name resolves to. A name that
	// doesn't exist is ErrNotFound.
	LookupIP(ctx context.Context, name string) ([]netip.Addr, error)
	// Dial connects to a TCP address from one of the machine's addresses,
	// or the one routing picks, and reads the first line the other side
	// sends within the timeout, as an SMTP server greets.
	Dial(ctx context.Context, req DialRequest) (DialResult, error)
	// FastCGI sends one request to a FastCGI server on a Unix socket of the
	// machine, such as a PHP-FPM pool's status page, and returns its
	// answer. A socket that isn't there, or that nothing listens on, is
	// ErrNotFound; one that isn't the owner's, or is a link, is refused.
	FastCGI(ctx context.Context, req FastCGIRequest) (FastCGIResponse, error)
}

// DialRequest is a TCP connection to try.
type DialRequest struct {
	// Address is host:port, such as gmail-smtp-in.l.google.com:25.
	Address string `json:"address" doc:"The host and port to connect to"`
	// Source is the machine's address to connect from; the one routing
	// picks when it isn't set.
	Source netip.Addr `json:"source,omitzero" doc:"The machine's address the connection comes from"`
	// Timeout bounds the connection and the greeting; zero means
	// DefaultDialTimeout.
	Timeout time.Duration `json:"timeout,omitempty" doc:"How long to wait, in nanoseconds"`
}

// DialResult is how a connection went.
type DialResult struct {
	// Connected says the connection was made; Greeting is the first line
	// the other side sent, if it sent one in time.
	Connected bool   `json:"connected" doc:"Whether the connection was made"`
	Greeting  string `json:"greeting,omitempty" doc:"The first line the other side sent"`
	// Remote is the address connected to.
	Remote string `json:"remote,omitempty" doc:"The address connected to"`
	// Error says why the connection failed, such as a timeout, which is
	// what a blocked port looks like.
	Error    string        `json:"error,omitempty" doc:"Why the connection failed"`
	Duration time.Duration `json:"duration" doc:"How long it took, in nanoseconds"`
}

// Limits of probes.
const (
	DefaultDialTimeout = 10 * time.Second
	MaxDialTimeout     = 30 * time.Second
	// maxGreeting is the longest first line a dial keeps.
	maxGreeting = 512
)

var probeNamePattern = lazyregexp.New(`^([A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?\.)*[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.?$`)

// ValidProbeName reports whether name is a host name a probe may look up.
func ValidProbeName(name string) bool {
	return len(name) > 0 && len(name) <= 253 && probeNamePattern.MatchString(name)
}

// Validate checks a dial request.
func (r DialRequest) Validate() error {
	host, port, err := net.SplitHostPort(r.Address)
	if err != nil {
		return fmt.Errorf("address %q: %w", r.Address, ErrInvalid)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("port %q: %w", port, ErrInvalid)
	}
	if _, err := netip.ParseAddr(host); err != nil && !ValidProbeName(host) {
		return fmt.Errorf("host %q: %w", host, ErrInvalid)
	}
	if r.Timeout < 0 || r.Timeout > MaxDialTimeout {
		return fmt.Errorf("timeout %s: %w", r.Timeout, ErrInvalid)
	}
	return nil
}

// EffectiveTimeout is the timeout a dial uses.
func (r DialRequest) EffectiveTimeout() time.Duration {
	if r.Timeout == 0 {
		return DefaultDialTimeout
	}
	return r.Timeout
}

// CleanGreeting keeps the printable start of a greeting's first line.
func CleanGreeting(line string) string {
	line, _, _ = strings.Cut(line, "\n")
	line = strings.TrimRight(line, "\r")
	line = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, line)
	if len(line) > maxGreeting {
		line = line[:maxGreeting]
	}
	return line
}
