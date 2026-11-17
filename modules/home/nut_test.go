package home

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/events"
)

func eventsQuery(typ string) events.Query { return events.Query{Types: []string{typ}, Limit: 100} }

// rackUPS is a USB UPS that powers the server and shuts it down five
// minutes into a power cut.
func rackUPS() NUTConfig {
	return NUTConfig{
		UPS: []UPSDevice{{
			Name: "rack", Driver: "usbhid-ups", Port: "auto", Description: `Rack "UPS" 1500`,
			VendorID: "051D", ProductID: "0002", Serial: "AS1234", Powers: true, ShutdownAfter: 300,
		}},
		Password: `s3cret\pw`,
	}
}

func TestNUTGolden(t *testing.T) {
	c := rackUPS()
	if c.Mode() != NUTStandalone {
		t.Errorf("mode = %s", c.Mode())
	}
	files, err := c.Render(racksailPrograms[0])
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "nut-standalone.golden", joinedFiles(files))

	// Shared with the network, with a second UPS that only powers the
	// switch, and another machine's UPS watched over IPv6.
	server := rackUPS()
	server.UPS[0].SharePassword = "watch-me"
	server.UPS = append(server.UPS, UPSDevice{Name: "switch", Driver: "blazer_ser", Port: "/dev/ttyS0"})
	server.Remote = []RemoteUPS{{Name: "nas", RemoteName: "ups", Host: "fd00::10", User: "monuser", Password: "secret"}}
	server.Listen = []netip.Addr{netip.IPv4Unspecified(), netip.IPv6Unspecified(), netip.MustParseAddr("127.0.0.1")}
	if server.Mode() != NUTNetServer {
		t.Errorf("mode = %s", server.Mode())
	}
	files, err = server.Render(racksailPrograms[0])
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "nut-netserver.golden", joinedFiles(files))

	// Only another machine's UPS, which powers this server, on a server
	// install.sh set up.
	client := NUTConfig{
		Remote:   []RemoteUPS{{Name: "synology", RemoteName: "ups", Host: "192.168.1.10", Port: 3493, User: "monuser", Password: "secret", Powers: true, ShutdownAfter: 120}},
		Password: "local",
	}
	if client.Mode() != NUTNetClient {
		t.Errorf("mode = %s", client.Mode())
	}
	files, err = client.Render("/usr/local/bin/racksail")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := files[upsConf]; ok {
		t.Error("a netclient renders a driver configuration")
	}
	golden(t, "nut-netclient.golden", joinedFiles(files))

	files, err = NUTConfig{}.Render(racksailPrograms[0])
	if err != nil || string(files[nutConf]) != nutHeader+"MODE=none\n" || len(files) != 1 {
		t.Errorf("no UPS renders %v, %v", files, err)
	}
}

// Only the UPSes that power the server count towards its supplies, and a
// server whose UPSes all power other things never shuts down for them. A
// UPS powering other things is watched as a secondary, so shutting the
// server down for another UPS never raises its forced shutdown, and the
// drivers' shutdown leaves its outlets on.
func TestNUTPowerValues(t *testing.T) {
	c := rackUPS()
	c.UPS = append(c.UPS, UPSDevice{Name: "lab", Driver: "usbhid-ups", Port: "auto"})
	files, err := c.Render(racksailPrograms[0])
	if err != nil {
		t.Fatal(err)
	}
	mon := string(files[upsmonConf])
	for _, want := range []string{"MONITOR rack@localhost 1 racksail \"s3cret\\\\pw\" primary\n", "MONITOR lab@localhost 0 racksail \"s3cret\\\\pw\" secondary\n", "MINSUPPLIES 1\n"} {
		if !strings.Contains(mon, want) {
			t.Errorf("upsmon.conf lacks %q:\n%s", want, mon)
		}
	}
	rack, lab, _ := strings.Cut(string(files[upsConf]), "[lab]")
	if strings.Contains(rack, "sdorder") || !strings.Contains(lab, "\tsdorder = -1\n") {
		t.Errorf("ups.conf turns off the wrong outlets:\n%s", files[upsConf])
	}
	c.UPS[0].Powers = false
	files, _ = c.Render(racksailPrograms[0])
	if mon := string(files[upsmonConf]); !strings.Contains(mon, "MINSUPPLIES 0\n") || strings.Contains(mon, "START-TIMER") {
		t.Errorf("a server no UPS powers:\n%s", mon)
	}
	if sched := string(files[upsschedConf]); strings.Contains(sched, "START-TIMER") {
		t.Errorf("a UPS that doesn't power the server shuts it down:\n%s", sched)
	}
}

// Every address NUT writes is one upscli_splitaddr reads back: IPv6 in
// brackets with its port, others with a port only when it isn't 3493.
func TestNUTHostPort(t *testing.T) {
	for _, tc := range []struct {
		host string
		port int
		want string
	}{
		{"192.168.1.10", 0, "192.168.1.10"},
		{"192.168.1.10", 3493, "192.168.1.10"},
		{"nas.home.arpa", 3494, "nas.home.arpa:3494"},
		{"fd00::10", 0, "[fd00::10]:3493"},
		{"fd00::10", 3500, "[fd00::10]:3500"},
	} {
		if got := nutHostPort(tc.host, tc.port); got != tc.want {
			t.Errorf("nutHostPort(%s, %d) = %s, want %s", tc.host, tc.port, got, tc.want)
		}
	}
}

// Other machines sign in as a user of their own, which can't raise the
// UPS's shutdown.
func TestNUTShareUsers(t *testing.T) {
	c := rackUPS()
	c.UPS[0].SharePassword = "for-the-nas"
	files, err := c.Render(racksailPrograms[0])
	if err != nil {
		t.Fatal(err)
	}
	users := string(files[upsdUsers])
	if !strings.Contains(users, "[rack-monitor]\n\tpassword = \"for-the-nas\"\n\tupsmon secondary\n") || strings.Count(users, "upsmon primary") != 1 {
		t.Errorf("upsd.users:\n%s", users)
	}
}

// upsd listens on loopback, and on the wildcards alone when sharing, so it
// never binds an address twice.
func TestNUTListen(t *testing.T) {
	c := rackUPS()
	c.Listen = []netip.Addr{netip.MustParseAddr("192.168.1.2"), netip.MustParseAddr("::1"), netip.MustParseAddr("192.168.1.2")}
	files, err := c.Render(racksailPrograms[0])
	if err != nil {
		t.Fatal(err)
	}
	if got := string(files[upsdConf]); got != nutHeader+"LISTEN 127.0.0.1 3493\nLISTEN ::1 3493\nLISTEN 192.168.1.2 3493\n" {
		t.Errorf("upsd.conf:\n%s", got)
	}
	c.Listen = []netip.Addr{netip.IPv4Unspecified(), netip.MustParseAddr("192.168.1.2")}
	files, _ = c.Render(racksailPrograms[0])
	if got := string(files[upsdConf]); got != nutHeader+"LISTEN ::1 3493\nLISTEN 0.0.0.0 3493\n" {
		t.Errorf("upsd.conf with the IPv4 wildcard:\n%s", got)
	}
}

func TestNUTRejects(t *testing.T) {
	for name, change := range map[string]func(*NUTConfig){
		"bad name":         func(c *NUTConfig) { c.UPS[0].Name = "Rack UPS" },
		"duplicate":        func(c *NUTConfig) { c.UPS = append(c.UPS, c.UPS[0]) },
		"bad driver":       func(c *NUTConfig) { c.UPS[0].Driver = "../x" },
		"bad vendor":       func(c *NUTConfig) { c.UPS[0].VendorID = "51d" },
		"bad port":         func(c *NUTConfig) { c.UPS[0].Port = "/etc/shadow" },
		"newline in desc":  func(c *NUTConfig) { c.UPS[0].Description = "a\nMONITOR x" },
		"no password":      func(c *NUTConfig) { c.Password = "" },
		"newline password": func(c *NUTConfig) { c.Password = "a\nb" },
		"long timer":       func(c *NUTConfig) { c.UPS[0].ShutdownAfter = 100000 },
		"invalid listen":   func(c *NUTConfig) { c.Listen = []netip.Addr{{}} },
		"multicast listen": func(c *NUTConfig) { c.Listen = []netip.Addr{netip.MustParseAddr("224.0.0.1")} },
		"bad remote host": func(c *NUTConfig) {
			c.Remote = []RemoteUPS{{Name: "nas", RemoteName: "ups", Host: "a b", User: "u", Password: "p"}}
		},
		"zoned remote host": func(c *NUTConfig) {
			c.Remote = []RemoteUPS{{Name: "nas", RemoteName: "ups", Host: "fe80::1%eth0", User: "u", Password: "p"}}
		},
		"bad remote user": func(c *NUTConfig) {
			c.Remote = []RemoteUPS{{Name: "nas", RemoteName: "ups", Host: "nas", User: "a b", Password: "p"}}
		},
		"remote, no pw": func(c *NUTConfig) { c.Remote = []RemoteUPS{{Name: "nas", RemoteName: "ups", Host: "nas", User: "u"}} },
		"remote same name": func(c *NUTConfig) {
			c.Remote = []RemoteUPS{{Name: "rack", RemoteName: "ups", Host: "nas", User: "u", Password: "p"}}
		},
	} {
		c := rackUPS()
		c.UPS = append([]UPSDevice(nil), c.UPS...)
		change(&c)
		if _, err := c.Render(racksailPrograms[0]); err == nil {
			t.Errorf("%s: rendered", name)
		}
	}
}

// upssched runs its CMDSCRIPT through a shell as NUT's user, so it is
// only ever the racksail binary where its package or install.sh put it.
func TestNUTEventProgram(t *testing.T) {
	for _, program := range racksailPrograms {
		files, err := rackUPS().Render(program)
		if err != nil {
			t.Fatal(err)
		}
		if want := "CMDSCRIPT \"" + program + " ups-event\"\n"; !strings.Contains(string(files[upsschedConf]), want) {
			t.Errorf("upssched.conf lacks %q:\n%s", want, files[upsschedConf])
		}
	}
	for _, bad := range []string{"", "racksail", "/usr/bin/racksail; reboot", "/tmp/racksail", "/opt/racksail/racksail"} {
		if _, err := rackUPS().Render(bad); err == nil {
			t.Errorf("rendered with upssched handing events to %q", bad)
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

// upssched hands racksail ups-event the UPS's name and the event, which
// reads them back.
func TestEventArg(t *testing.T) {
	ev, ok := eventFromArg(EventArg("rack", "onbatt"))
	if !ok || ev.UPS != "rack" || ev.Event != "onbatt" {
		t.Errorf("eventFromArg = %+v, %v", ev, ok)
	}
	for _, bad := range []string{"", "rack", "rack.", ".onbatt", "Rack UPS.onbatt", "rack.on-batt", "rack.onbatt;reboot"} {
		if _, ok := eventFromArg(bad); ok {
			t.Errorf("eventFromArg(%q) passed", bad)
		}
	}
}
