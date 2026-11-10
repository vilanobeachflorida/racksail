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
	for out, want := range map[string]string{
		"PHP 8.2.20 (cli) (built: Jun  4 2024)": "8.2", "PHP 7.4.33": "7.4", "PHP 8.3 (cli)": "8.3", "nothing": "", "PHP ": "",
		"PHP  \n": "", "PHP x.y.z": "", "PHP 8.": "", "PHP 1234.5": "",
	} {
		if got := phpMajorMinor([]byte(out)); got != want {
			t.Errorf("%q read as %q, want %q", out, got, want)
		}
	}
}

func FuzzGuessDomain(f *testing.F) {
	f.Add("/var/www/example.org")
	f.Fuzz(func(t *testing.T, dir string) {
		if d := GuessDomain(dir); d != "" && (!capabilities.ValidDNSName(d) || strings.ContainsAny(d, "/ ")) {
			t.Fatalf("%q guessed %q", dir, d)
		}
	})
}

func FuzzPHPMajorMinor(f *testing.F) {
	f.Add([]byte("PHP 8.2.20 (cli) (built: Jun  4 2024 12:00:00) (NTS)\nCopyright (c) The PHP Group\n"))
	f.Add([]byte("PHP  \n"))
	f.Fuzz(func(t *testing.T, out []byte) {
		v := phpMajorMinor(out)
		if v == "" {
			return
		}
		major, minor, ok := strings.Cut(v, ".")
		if !ok || major == "" || minor == "" || strings.Trim(major+minor, "0123456789") != "" {
			t.Fatalf("%q read as %q", out, v)
		}
	})
}
