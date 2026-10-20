package linux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// errNotPublic is what connecting to an address that isn't public fails
// with.
var errNotPublic = errors.New("not a public address")

// publicOnly refuses connections to addresses that aren't public, and to
// the server's own public addresses, whose services the firewall may keep
// from everyone else. It runs on the address actually dialled, after the
// name resolved, so a name that resolves to the server's own network is
// caught too.
func publicOnly(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || !system.PublicAddress(ap.Addr()) || ownAddress(ap.Addr(), interfaceAddrs) {
		return fmt.Errorf("%s: %w", address, errNotPublic)
	}
	return nil
}

// interfaceAddrs lists the addresses on the server's interfaces.
var interfaceAddrs = net.InterfaceAddrs

// ownAddress reports whether an address is on one of the server's
// interfaces; when they can't be listed, every address counts as its own.
func ownAddress(addr netip.Addr, list func() ([]net.Addr, error)) bool {
	addrs, err := list()
	if err != nil {
		return true
	}
	addr = addr.Unmap()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(n.IP); ok && ip.Unmap() == addr {
				return true
			}
		}
	}
	return false
}

// publicClient downloads from public addresses only: through no proxy, so
// that the check sees the server's own address, and following redirects
// only to https URLs that pass system.CheckPublicURL.
func publicClient() *http.Client {
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second, Control: publicOnly}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = dialer.DialContext
	transport.ResponseHeaderTimeout = time.Minute
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("too many redirects")
			}
			return system.CheckPublicURL(req.URL.String())
		},
	}
}

// FetchPublic implements system.PublicFetcher.
func (p *packages) FetchPublic(ctx context.Context, url string) (io.ReadCloser, error) {
	if err := system.CheckPublicURL(url); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := publicClient().Do(req)
	if err != nil {
		return nil, publicErr("downloading", url, err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("downloading %s: the server answered %d", url, resp.StatusCode)
	}
	return resp.Body, nil
}

// FetchPublicSize implements system.PublicFetcher with a HEAD request.
func (p *packages) FetchPublicSize(ctx context.Context, url string) (int64, error) {
	if err := system.CheckPublicURL(url); err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := publicClient().Do(req)
	if err != nil {
		return 0, publicErr("asking about", url, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength < 0 {
		return 0, fmt.Errorf("%s doesn't say how large it is (the server answered %d): %w", url, resp.StatusCode, system.ErrNotFound)
	}
	return resp.ContentLength, nil
}

// publicErr says a download was refused for where it led, without saying
// more of the network behind the server than that.
func publicErr(what, url string, err error) error {
	if errors.Is(err, errNotPublic) || errors.Is(err, system.ErrInvalid) {
		return fmt.Errorf("%s %s: it leads to an address that isn't public: %w", what, url, system.ErrInvalid)
	}
	return fmt.Errorf("%s %s: %w", what, url, err)
}

var _ system.PublicFetcher = (*packages)(nil)
