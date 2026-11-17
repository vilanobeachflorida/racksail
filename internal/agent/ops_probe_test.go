package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestLookupPublicAddress(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)

	// Nothing answers: no address, and why.
	res, err := LookupPublicAddress.Call(ctx, c, PublicAddressInput{Family: 6}, CallOptions{})
	if err != nil || res.Address != "" || res.Error == "" {
		t.Errorf("no answer = %+v, %v", res, err)
	}
	// The first service's answer isn't an address, so the second is asked.
	m.SetDownload("https://ipv4.icanhazip.com/", []byte("<html>busy</html>\n"))
	m.SetDownload("https://api.ipify.org/", []byte("198.51.100.7"))
	res, err = LookupPublicAddress.Call(ctx, c, PublicAddressInput{Family: 4}, CallOptions{})
	if err != nil || res.Address != "198.51.100.7" || res.Source != "https://api.ipify.org/" || res.CarrierNAT {
		t.Errorf("second service = %+v, %v", res, err)
	}
	// The carrier's own range is flagged; private and other families aren't
	// addresses the internet reaches the server at.
	m.SetDownload("https://ipv4.icanhazip.com/", []byte("100.64.12.34\n"))
	if res, _ := LookupPublicAddress.Call(ctx, c, PublicAddressInput{Family: 4}, CallOptions{}); res.Address != "100.64.12.34" || !res.CarrierNAT {
		t.Errorf("carrier NAT = %+v", res)
	}
	for answer, want := range map[string]string{"10.0.0.7": "isn't", "2001:db8::7": "asked for an IPv4", "192.0.0.9": "isn't"} {
		m.SetDownload("https://ipv4.icanhazip.com/", []byte(answer))
		m.SetDownload("https://api.ipify.org/", []byte(answer))
		res, err := LookupPublicAddress.Call(ctx, c, PublicAddressInput{Family: 4}, CallOptions{})
		if err != nil || res.Address != "" || !strings.Contains(strings.ReplaceAll(res.Error, "is not", "isn't"), want) {
			t.Errorf("%s = %+v, %v", answer, res, err)
		}
	}
	if _, err := LookupPublicAddress.Call(ctx, c, PublicAddressInput{Family: 5}, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("family 5: %v", err)
	}
	// Outside the simulated server, examples are refused too.
	if _, err := parseEchoAnswer([]byte("203.0.113.9"), 4, false); err == nil {
		t.Error("a documentation address passed")
	}
}
