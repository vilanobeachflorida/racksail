package generic

import (
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
)

func TestGuessDomain(t *testing.T) {
	for dir, want := range map[string]string{
		"/var/www/example.org": "example.org", "/var/www/html": "", "/home/jo/Example.COM": "example.com", "/var/www/a..b": "",
	} {
		if got := GuessDomain(dir); got != want {
			t.Errorf("%s = %q, want %q", dir, got, want)
		}
	}
	if phpMajorMinor([]byte("PHP 8.2.20 (cli)")) != "8.2" || phpMajorMinor([]byte("nothing")) != "" {
		t.Error("PHP's version doesn't read")
	}
}

func FuzzGuessDomain(f *testing.F) {
	f.Add("/var/www/example.org")
	f.Fuzz(func(t *testing.T, dir string) {
		if d := GuessDomain(dir); d != "" && (!capabilities.ValidDNSName(d) || strings.ContainsAny(d, "/ ")) {
			t.Fatalf("%q guessed %q", dir, d)
		}
		phpMajorMinor([]byte(dir))
	})
}
