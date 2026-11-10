package monitoring

import (
	"bytes"
	"compress/gzip"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// What the module reads from outside, fuzzed: the registries' files the
// agent downloads, what visitors and sshd write into the logs it reads,
// and the dumps of figures restores bring back.

const sampleRegistry = `2|ripencc|20261018|5|19830101|20261017|+0000
ripencc|*|ipv4|*|3|summary
ripencc|DE|ipv4|198.19.160.0|4096|20100101|allocated|abc
ripencc|DE|ipv4|198.19.176.0|1024|20100101|assigned|abc
ripencc|NL|ipv4|203.0.113.0|256|20100101|allocated|def
ripencc|RU|ipv6|2001:db8:8000::|35|20100101|allocated|ghi
ripencc|ZZ|ipv4|198.19.240.0|4096|20100101|available|
`

// A registry's file becomes ranges of one family each, in countries by
// their codes, which merge into sorted ranges that don't overlap, and
// which the encoded data looks addresses up in as the ranges say.
func FuzzParseRegistry(f *testing.F) {
	f.Add([]byte(sampleRegistry))
	f.Add([]byte("2|arin|1|1|1|1|+0000\narin|US|ipv4|0.0.0.0|4294967296|1|allocated\narin|CA|ipv4|255.255.255.255|1|1|assigned\n"))
	f.Add([]byte("2.3|apnic|1|1|1|1|+1000\napnic|JP|ipv6|::|0|1|allocated\napnic|AU|ipv6|ffff::|128|1|assigned\n"))
	f.Add([]byte("2|lacnic\nlacnic|BR|ipv4|10.0.0.0|256|1|allocated\nlacnic|AR|ipv4|10.0.0.128|256|1|allocated\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, ranges, err := parseRegistry(bytes.NewReader(data))
		if err != nil {
			return
		}
		for _, r := range ranges {
			if !r.Start.IsValid() || !r.End.IsValid() || r.Start.Is4() != r.End.Is4() || r.End.Less(r.Start) {
				t.Fatalf("a range of %s from %s to %s", r.CC, r.Start, r.End)
			}
			if !countryCode.MatchString(r.CC) || r.CC == "ZZ" {
				t.Fatalf("a range in %q", r.CC)
			}
		}
		merged := mergeRanges(slices.Clone(ranges))
		for i := 1; i < len(merged); i++ {
			prev, cur := merged[i-1], merged[i]
			if prev.End.Is4() == cur.Start.Is4() && !prev.End.Less(cur.Start) {
				t.Fatalf("%s-%s overlaps %s-%s", prev.Start, prev.End, cur.Start, cur.End)
			}
		}
		raw, err := encodeGeo(merged)
		if err != nil {
			t.Fatal(err)
		}
		g, err := decodeGeo(raw)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range merged {
			for _, a := range []netip.Addr{r.Start, r.End} {
				if got := g.country(a); got != r.CC {
					t.Fatalf("country(%s) = %q, want %q", a, got, r.CC)
				}
			}
		}
	})
}

// A user agent gives a device, browser and system of the few the screens
// know, and a bot's name that is short, one line and fit for the key the
// analytics keep it under.
func FuzzUserAgent(f *testing.F) {
	for _, ua := range []string{firefox, iphone, gptbot, google, "", "curl/8.11.0", "Mozilla/5.0 (iPad; CPU OS 18_0 like Mac OS X)",
		"SomeNewCrawler/0.1 (+https://crawler.example)", "x|y bot", "\x00\xffbot"} {
		f.Add(ua)
	}
	devices := []string{DeviceDesktop, DeviceMobile, DeviceTablet, DeviceOther}
	browsers := []string{"Edge", "Opera", "Samsung Internet", "Firefox", "Chrome", "Safari", "Other"}
	systems := []string{"Windows", "iOS", "Android", "ChromeOS", "macOS", "Linux", "Other"}
	f.Fuzz(func(t *testing.T, ua string) {
		info := parseAgent(ua)
		if !slices.Contains(devices, info.Device) || !slices.Contains(browsers, info.Browser) || !slices.Contains(systems, info.OS) {
			t.Fatalf("parseAgent(%q) = %+v", ua, info)
		}
		name := botName(ua)
		if name == "" || len(name) > 40 || strings.ContainsAny(name, "|\n\r") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			t.Fatalf("botName(%q) = %q", ua, name)
		}
	})
}

// A referrer is a host name, an address or an app's package, or nothing.
func FuzzReferrerHost(f *testing.F) {
	for _, ref := range []string{"https://www.news.example/story?id=1", "http://user:pw@forum.example:8080/", "android-app://com.example.app/",
		"https://[2001:db8::1]:8443/", "https://bad host.example/", "https://exa\x00mple.com", "https://ÄÖ.example/", "not a url", ""} {
		f.Add(ref)
	}
	own := func(host string) bool { return host == "shop.example.com" }
	f.Fuzz(func(t *testing.T, ref string) {
		host := referrerHost(ref, own)
		if host == "" {
			return
		}
		if _, err := netip.ParseAddr(host); err == nil {
			return
		}
		if len(host) > 253 || !referrerName.MatchString(host) || own(host) {
			t.Fatalf("referrerHost(%q) = %q", ref, host)
		}
	})
}

// What sshd logs becomes a security event with an address for its source,
// or none.
func FuzzSSHEvent(f *testing.F) {
	for _, line := range []string{
		"Failed password for root from 203.0.113.9 port 40022 ssh2",
		"Invalid user admin from 2001:db8::7 port 51234",
		"Accepted publickey for deploy from 198.51.100.4 port 60000 ssh2: ED25519 SHA256:abc",
		"Accepted password for from from <script> port 1",
		"Failed password for invalid user x from  port",
		"Connection closed by 203.0.113.9 port 40022",
	} {
		f.Add(line)
	}
	f.Fuzz(func(t *testing.T, line string) {
		ev, ok := sshEvent(system.JournalEntry{Time: time.Unix(0, 0), Message: line})
		if !ok {
			return
		}
		if ev.Kind != "ssh" || ev.Message != line {
			t.Fatalf("sshEvent(%q) = %+v", line, ev)
		}
		if ev.Source != "" {
			if _, err := netip.ParseAddr(ev.Source); err != nil {
				t.Fatalf("sshEvent(%q) has the source %q", line, ev.Source)
			}
		}
	})
}

// A dump of figures is read from a backup, which may have been changed
// since it was written: what is read holds to what the module records, and
// writes and reads back the same.
func FuzzReadFigures(f *testing.F) {
	header := `{"format":1,"taken":"2026-10-19T09:00:00Z"}` + "\n"
	f.Add([]byte(header + `{"h":{"hour":1792400400,"requests":3,"visitors":2,"durHist":[1,2]}}` + "\n" + `{"d":{"day":"2026-10-19","dim":"page","key":"/","hits":1}}` + "\n"))
	f.Add([]byte(header))
	f.Add([]byte(header + `{"h":{"hour":-3600,"requests":1}}` + "\n"))
	f.Add([]byte(header + `{"d":{"day":"2026-10-19","dim":"page","key":"\u00ff\ud800","hits":1e3}}` + "\n"))
	f.Add([]byte(`{"format":1}{"format":1}` + "\n" + `{"h":{"hour":3600,"durSum":1e400}}`))
	f.Fuzz(func(t *testing.T, lines []byte) {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		zw.Write(lines)
		zw.Close()
		hours, days, err := readFigures([][]byte{buf.Bytes()})
		if err != nil {
			return
		}
		w := &figuresWriter{taken: start}
		for i := range hours {
			if err := hours[i].check(); err != nil {
				t.Fatalf("an hour read that doesn't hold: %v", err)
			}
			if err := w.put(figureLine{Hour: &hours[i]}); err != nil {
				t.Fatal(err)
			}
		}
		for i := range days {
			if err := days[i].check(); err != nil {
				t.Fatalf("a day read that doesn't hold: %v", err)
			}
			if err := w.put(figureLine{Day: &days[i]}); err != nil {
				t.Fatal(err)
			}
		}
		if len(hours)+len(days) == 0 {
			return
		}
		if err := w.close(); err != nil {
			t.Fatal(err)
		}
		again, againDays, err := readFigures(w.files)
		if err != nil {
			t.Fatalf("reading back what was read: %v", err)
		}
		for i := range hours {
			if len(hours[i].DurHist) == 0 {
				hours[i].DurHist = nil
			}
		}
		if !reflect.DeepEqual(again, hours) || !reflect.DeepEqual(againDays, days) {
			t.Fatalf("read back %+v %+v, want %+v %+v", again, againDays, hours, days)
		}
	})
}
