package home

import (
	"bytes"
	"fmt"
	"net/netip"
	"sort"
	"testing"
)

func joinedFiles(files map[string][]byte) []byte {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var b bytes.Buffer
	for _, n := range names {
		fmt.Fprintf(&b, "### %s\n%s\n", n, files[n])
	}
	return b.Bytes()
}

func rackUPS() NUTConfig {
	return NUTConfig{
		Mode: NUTStandalone,
		UPS: []UPSDevice{{
			Name: "rack", Driver: "usbhid-ups", Description: `Rack "UPS" 1500`,
			VendorID: "051D", ProductID: "0002", Serial: "AS1234",
		}},
		User:            "racksail",
		Password:        `s3cret\pw`,
		ShutdownAfter:   300,
		ShutdownCommand: []string{"/usr/bin/systemctl", "poweroff"},
		EventCommand:    []string{"/usr/bin/racksail", "ups-event"},
	}
}

func TestNUTGolden(t *testing.T) {
	files, err := rackUPS().Render()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "nut-standalone.golden", joinedFiles(files))

	server := rackUPS()
	server.Mode = NUTNetServer
	server.ShutdownAfter = 0
	server.Listen = []netip.Addr{netip.MustParseAddr("192.168.1.2")}
	files, err = server.Render()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "nut-netserver.golden", joinedFiles(files))

	client := NUTConfig{
		Mode: NUTNetClient, RemoteHost: "192.168.1.10", RemoteUPS: "ups",
		User: "monuser", Password: "secret",
		ShutdownCommand: []string{"/usr/bin/systemctl", "poweroff"},
		EventCommand:    []string{"/usr/bin/racksail", "ups-event"},
	}
	files, err = client.Render()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := files["/etc/nut/ups.conf"]; ok {
		t.Error("a netclient renders a driver configuration")
	}
	golden(t, "nut-netclient.golden", joinedFiles(files))
}

func TestNUTRejects(t *testing.T) {
	for name, change := range map[string]func(*NUTConfig){
		"no mode":          func(c *NUTConfig) { c.Mode = "" },
		"no UPS":           func(c *NUTConfig) { c.UPS = nil },
		"bad name":         func(c *NUTConfig) { c.UPS[0].Name = "Rack UPS" },
		"duplicate":        func(c *NUTConfig) { c.UPS = append(c.UPS, c.UPS[0]) },
		"bad driver":       func(c *NUTConfig) { c.UPS[0].Driver = "../x" },
		"bad vendor":       func(c *NUTConfig) { c.UPS[0].VendorID = "51d" },
		"newline in desc":  func(c *NUTConfig) { c.UPS[0].Description = "a\nMONITOR x" },
		"no password":      func(c *NUTConfig) { c.Password = "" },
		"newline password": func(c *NUTConfig) { c.Password = "a\nb" },
		"bad user":         func(c *NUTConfig) { c.User = "a b" },
		"long timer":       func(c *NUTConfig) { c.ShutdownAfter = 100000 },
		"relative command": func(c *NUTConfig) { c.ShutdownCommand = []string{"poweroff"} },
		"shell in command": func(c *NUTConfig) { c.EventCommand = []string{"/usr/bin/racksail", "a;b"} },
		"no remote host": func(c *NUTConfig) {
			c.Mode = NUTNetClient
			c.RemoteUPS = "ups"
		},
	} {
		c := rackUPS()
		c.UPS = append([]UPSDevice(nil), c.UPS...)
		change(&c)
		if _, err := c.Render(); err == nil {
			t.Errorf("%s: rendered", name)
		}
	}
}

func TestNUTQuote(t *testing.T) {
	for in, want := range map[string]string{
		"plain":    `"plain"`,
		`a "b" c`:  `"a \"b\" c"`,
		`back\sla`: `"back\\sla"`,
	} {
		if got := nutQuote(in); got != want {
			t.Errorf("nutQuote(%q) = %s, want %s", in, got, want)
		}
	}
}
