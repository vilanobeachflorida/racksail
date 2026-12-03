package home

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// NUTMode is how Network UPS Tools runs on this server.
type NUTMode string

const (
	// NUTNone runs nothing: no UPS is set up.
	NUTNone NUTMode = "none"
	// NUTStandalone talks to UPSes plugged into this server and serves
	// only this server.
	NUTStandalone NUTMode = "standalone"
	// NUTNetServer also lets other machines on the network watch them.
	NUTNetServer NUTMode = "netserver"
	// NUTNetClient only watches UPSes other machines' NUT servers talk to.
	NUTNetClient NUTMode = "netclient"
)

// UPSDevice is a UPS plugged into this server, which a NUT driver talks to.
type UPSDevice struct {
	// Name is the UPS's name in NUT, such as rack.
	Name   string `json:"name" doc:"The UPS's name in NUT"`
	Driver string `json:"driver" doc:"The NUT driver"`
	// Port is where the driver finds the UPS; auto for USB.
	Port        string `json:"port,omitempty" doc:"Where the driver finds the UPS; auto for USB"`
	Description string `json:"description,omitempty" doc:"What the UPS is"`
	// VendorID, ProductID and Serial pick one of several USB units.
	VendorID  string `json:"vendorId,omitempty" doc:"The USB vendor ID"`
	ProductID string `json:"productId,omitempty" doc:"The USB product ID"`
	Serial    string `json:"serial,omitempty" doc:"The UPS's serial number"`
	// Powers says the UPS powers this server, so upsmon shuts it down when
	// the UPS runs out; otherwise it is watched alone: upsmon watches it as
	// a secondary, so it never raises the UPS's forced shutdown, and the
	// drivers' shutdown at the end of the server's leaves its outlets on.
	Powers bool `json:"powers,omitempty" doc:"Whether the UPS powers this server"`
	// ShutdownAfter shuts the server down that many seconds after the
	// power goes out, instead of waiting for a low battery.
	ShutdownAfter int `json:"shutdownAfter,omitempty" doc:"Seconds on battery before the server shuts down; 0 waits for the low battery"`
	// SharePassword lets other machines watch the UPS, signing in as
	// <name>-monitor with it; empty keeps it to this server.
	SharePassword string `json:"sharePassword,omitempty" doc:"The password other machines watch the UPS with; not shared when empty"`
}

// RemoteUPS is a UPS another machine's NUT server talks to, which this
// server watches.
type RemoteUPS struct {
	// Name is the UPS's name in Racksail, which its events carry.
	Name string `json:"name" doc:"The UPS's name in Racksail"`
	// RemoteName is its name on the server it is plugged into.
	RemoteName string `json:"remoteName" doc:"The UPS's name on the NUT server it is plugged into"`
	Host       string `json:"host" doc:"The NUT server's host name or address"`
	Port       int    `json:"port,omitempty" doc:"The NUT server's port; 3493 when left out"`
	User       string `json:"user" doc:"Who to sign in to the NUT server as"`
	Password   string `json:"password" doc:"The password to sign in with"`
	// Powers and ShutdownAfter are as for a UPSDevice.
	Powers        bool `json:"powers,omitempty" doc:"Whether the UPS powers this server"`
	ShutdownAfter int  `json:"shutdownAfter,omitempty" doc:"Seconds on battery before the server shuts down; 0 waits for the low battery"`
}

// NUTConfig is everything NUT needs on this server. Rendering it is pure;
// the agent writes the files and restarts the services.
type NUTConfig struct {
	UPS    []UPSDevice `json:"ups,omitempty" doc:"The UPSes plugged into this server"`
	Remote []RemoteUPS `json:"remote,omitempty" doc:"The UPSes of other machines' NUT servers this server watches"`
	// Listen are the addresses upsd listens on besides the loopback ones,
	// for the other machines watching shared UPSes. An unspecified address,
	// 0.0.0.0 or ::, listens on every address of its family.
	Listen []netip.Addr `json:"listen,omitempty" doc:"The addresses upsd listens on besides the loopback ones, when a UPS is shared"`
	// Password is what upsmon signs in to upsd on this server with, as the
	// user racksail: the resolved secret, never a reference.
	Password string `json:"password" doc:"The password upsmon signs in to upsd on this server with"`
}

// Fixed parts of the configuration. They run as root or as NUT's user, so
// they never come from a request.
var (
	// nutShutdownCommand is what upsmon runs to power the server off.
	nutShutdownCommand = []string{"/sbin/shutdown", "-h", "+0"}
	// racksailPrograms are where the racksail binary may be: where its
	// Debian package puts it, and where install.sh and the installer do.
	// upssched hands every event to the one the server has, through a
	// shell, so it is only ever one of these.
	racksailPrograms = []string{"/usr/bin/racksail", "/usr/local/bin/racksail"}
)

// nutEventCommand is the racksail command upssched hands every UPS event
// and timer, with the UPS's name and the event as its argument, so the
// panel can raise alerts.
const nutEventCommand = "ups-event"

// nutUser is who upsmon signs in to upsd on this server as.
const nutUser = "racksail"

// nutSpoolDir is where racksail ups-event leaves events for the panel. NUT's
// user writes there and the agent reads and removes what it finds.
const nutSpoolDir = "/var/lib/racksail-nut/events"

var (
	nutName   = lazyregexp.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	nutRemote = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	nutDriver = lazyregexp.New(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	nutHex    = lazyregexp.New(`^[0-9a-fA-F]{4}$`)
	nutLogin  = lazyregexp.New(`^[A-Za-z0-9_.-]{1,32}$`)
)

// nutEvents are the upsmon notifications Racksail hears about.
var nutEvents = []string{"ONLINE", "ONBATT", "LOWBATT", "FSD", "COMMOK", "COMMBAD", "SHUTDOWN", "REPLBATT", "NOCOMM"}

// shutdownTimer is the upssched timer of a UPS whose server shuts down a
// while after the power goes out; racksail ups-event raises the shutdown
// when it runs out.
const shutdownTimer = "deadline"

// Mode is how NUT runs for the configuration.
func (c NUTConfig) Mode() NUTMode {
	switch {
	case len(c.UPS) == 0 && len(c.Remote) == 0:
		return NUTNone
	case len(c.UPS) == 0:
		return NUTNetClient
	}
	for _, u := range c.UPS {
		if u.SharePassword != "" {
			return NUTNetServer
		}
	}
	return NUTStandalone
}

// NUT's configuration files Racksail writes, by name under /etc/nut.
const (
	nutConf      = "nut.conf"
	upsConf      = "ups.conf"
	upsdConf     = "upsd.conf"
	upsdUsers    = "upsd.users"
	upsmonConf   = "upsmon.conf"
	upsschedConf = "upssched.conf"
)

// nutFiles are every file Racksail writes, in the order they are written.
var nutFiles = []string{nutConf, upsConf, upsdConf, upsdUsers, upsmonConf, upsschedConf}

// Render returns NUT's configuration files by their name under /etc/nut,
// with upssched handing events to the racksail binary at program, one of
// racksailPrograms. Files a mode doesn't use are left out.
func (c NUTConfig) Render(program string) (map[string][]byte, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	mode := c.Mode()
	files := map[string][]byte{nutConf: []byte(nutHeader + fmt.Sprintf("MODE=%s\n", mode))}
	if mode == NUTNone {
		return files, nil
	}
	if !slices.Contains(racksailPrograms, program) {
		return nil, fmt.Errorf("upssched can't hand events to %q, which isn't where the racksail binary is installed", program)
	}
	files[upsmonConf] = c.upsmon()
	files[upsschedConf] = c.upssched(program)
	if mode != NUTNetClient {
		files[upsConf] = c.upsConf()
		files[upsdConf] = c.upsdConf()
		files[upsdUsers] = c.upsdUsers()
	}
	return files, nil
}

// nutHeader starts every file, so nobody edits them by hand.
const nutHeader = system.GeneratedHeader + "\n"

func (c NUTConfig) upsConf() []byte {
	var b bytes.Buffer
	b.WriteString(nutHeader)
	b.WriteString("maxretry = 3\n")
	for _, u := range c.UPS {
		fmt.Fprintf(&b, "\n[%s]\n", u.Name)
		fmt.Fprintf(&b, "\tdriver = %s\n", u.Driver)
		port := u.Port
		if port == "" {
			port = "auto"
		}
		fmt.Fprintf(&b, "\tport = %s\n", nutQuote(port))
		if u.Description != "" {
			fmt.Fprintf(&b, "\tdesc = %s\n", nutQuote(u.Description))
		}
		if u.VendorID != "" {
			fmt.Fprintf(&b, "\tvendorid = %s\n", strings.ToLower(u.VendorID))
		}
		if u.ProductID != "" {
			fmt.Fprintf(&b, "\tproductid = %s\n", strings.ToLower(u.ProductID))
		}
		if u.Serial != "" {
			fmt.Fprintf(&b, "\tserial = %s\n", nutQuote(u.Serial))
		}
		// Once the server has shut down, upsdrvctl shutdown turns off the
		// outlets of every UPS but those with sdorder -1, which a UPS
		// powering other equipment keeps on.
		if !u.Powers {
			b.WriteString("\tsdorder = -1\n")
		}
	}
	return b.Bytes()
}

// listenAddresses are what upsd listens on: the loopback addresses, and
// those for other machines. A wildcard of a family covers its loopback
// address, which upsd would otherwise fail to bind a second time.
func (c NUTConfig) listenAddresses() []netip.Addr {
	loop4, loop6 := netip.MustParseAddr("127.0.0.1"), netip.IPv6Loopback()
	var out []netip.Addr
	wild4 := slices.Contains(c.Listen, netip.IPv4Unspecified())
	wild6 := slices.Contains(c.Listen, netip.IPv6Unspecified())
	if !wild4 {
		out = append(out, loop4)
	}
	if !wild6 {
		out = append(out, loop6)
	}
	for _, a := range c.Listen {
		a = a.Unmap()
		if a.IsLoopback() || slices.Contains(out, a) || (wild4 && a.Is4() && !a.IsUnspecified()) || (wild6 && a.Is6() && !a.IsUnspecified()) {
			continue
		}
		out = append(out, a)
	}
	return out
}

func (c NUTConfig) upsdConf() []byte {
	var b bytes.Buffer
	b.WriteString(nutHeader)
	for _, a := range c.listenAddresses() {
		fmt.Fprintf(&b, "LISTEN %s %d\n", a, defaultNUTPort)
	}
	return b.Bytes()
}

func (c NUTConfig) upsdUsers() []byte {
	var b bytes.Buffer
	b.WriteString(nutHeader)
	fmt.Fprintf(&b, "[%s]\n\tpassword = %s\n\tupsmon primary\n", nutUser, nutQuote(c.Password))
	// Other machines get users of their own, which may watch the UPS and
	// shut down with it but never raise its shutdown themselves.
	for _, u := range c.UPS {
		if u.SharePassword != "" {
			fmt.Fprintf(&b, "\n[%s]\n\tpassword = %s\n\tupsmon secondary\n", ShareUser(u.Name), nutQuote(u.SharePassword))
		}
	}
	return b.Bytes()
}

// ShareUser is who other machines sign in as to watch a shared UPS.
func ShareUser(ups string) string { return ups + "-monitor" }

// monitored are the UPSes upsmon watches, as its MONITOR lines and
// upssched's AT lines name them, with the Racksail name of each.
type monitored struct {
	name, system, user, password, role string
	powers                             bool
	shutdownAfter                      int
}

// A UPS plugged into this server is watched as its primary, which raises
// the forced shutdown on it when this server shuts down for it, so the
// machines watching it shut down too and its outlets go off; upsmon raises
// it on every UPS it is the primary of, so one that powers other equipment
// is watched as a secondary, which never raises it.
func (c NUTConfig) monitored() []monitored {
	var out []monitored
	for _, u := range c.UPS {
		role := "secondary"
		if u.Powers {
			role = "primary"
		}
		out = append(out, monitored{name: u.Name, system: u.Name + "@localhost", user: nutUser, password: c.Password, role: role, powers: u.Powers, shutdownAfter: u.ShutdownAfter})
	}
	for _, r := range c.Remote {
		out = append(out, monitored{name: r.Name, system: r.RemoteName + "@" + nutHostPort(r.Host, r.Port), user: r.User, password: r.Password, role: "secondary", powers: r.Powers, shutdownAfter: r.ShutdownAfter})
	}
	return out
}

// nutHostPort writes a host as NUT's upscli_splitaddr reads it: IPv6
// addresses in brackets, since a colon would otherwise end the host, and
// the port only when it isn't the usual one.
func nutHostPort(host string, port int) string {
	if a, err := netip.ParseAddr(host); err == nil && a.Is6() && !a.Is4In6() {
		host = "[" + a.String() + "]"
		if port == 0 {
			port = defaultNUTPort
		}
	}
	if port != 0 && port != defaultNUTPort || strings.HasPrefix(host, "[") {
		return host + ":" + strconv.Itoa(port)
	}
	return host
}

func (c NUTConfig) upsmon() []byte {
	var b bytes.Buffer
	b.WriteString(nutHeader)
	supplies := 0
	for _, m := range c.monitored() {
		power := 0
		if m.powers {
			power, supplies = 1, 1
		}
		fmt.Fprintf(&b, "MONITOR %s %d %s %s %s\n", m.system, power, m.user, nutQuote(m.password), m.role)
	}
	// One UPS powering the server is enough to keep it running, so a
	// server with two power supplies on two UPSes shuts down only once
	// both run out; a server watching UPSes that don't power it never
	// shuts down for them.
	fmt.Fprintf(&b, "MINSUPPLIES %d\n", supplies)
	fmt.Fprintf(&b, "SHUTDOWNCMD %s\n", nutQuote(strings.Join(nutShutdownCommand, " ")))
	fmt.Fprintf(&b, "NOTIFYCMD %s\n", nutQuote("/usr/sbin/upssched"))
	b.WriteString("POLLFREQ 5\nPOLLFREQALERT 5\nHOSTSYNC 15\nDEADTIME 15\nPOWERDOWNFLAG /etc/killpower\nRBWARNTIME 43200\nNOCOMMWARNTIME 300\nFINALDELAY 5\n")
	for _, ev := range nutEvents {
		fmt.Fprintf(&b, "NOTIFYFLAG %s SYSLOG+EXEC\n", ev)
	}
	return b.Bytes()
}

func (c NUTConfig) upssched(program string) []byte {
	var b bytes.Buffer
	b.WriteString(nutHeader)
	fmt.Fprintf(&b, "CMDSCRIPT %s\n", nutQuote(program+" "+nutEventCommand))
	b.WriteString("PIPEFN /run/nut/upssched.pipe\nLOCKFN /run/nut/upssched.lock\n")
	for _, m := range c.monitored() {
		b.WriteString("\n")
		for _, ev := range nutEvents {
			fmt.Fprintf(&b, "AT %s %s EXECUTE %s\n", ev, m.system, EventArg(m.name, strings.ToLower(ev)))
		}
		if m.powers && m.shutdownAfter > 0 {
			fmt.Fprintf(&b, "AT ONBATT %s START-TIMER %s %d\n", m.system, EventArg(m.name, shutdownTimer), m.shutdownAfter)
			fmt.Fprintf(&b, "AT ONLINE %s CANCEL-TIMER %s\n", m.system, EventArg(m.name, shutdownTimer))
		}
	}
	return b.Bytes()
}

// EventArg is what upssched hands racksail ups-event for an event of a UPS:
// its Racksail name and the event, such as rack.onbatt. Both are made of
// letters, digits, - and _, so upssched's shell passes it as it is.
func EventArg(ups, event string) string { return ups + "." + event }

// nutQuote writes a value the way NUT's parser reads it back: in double
// quotes, with backslashes and quotes escaped.
func nutQuote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(s) + `"`
}

func (c NUTConfig) check() error {
	var errs []error
	names := map[string]bool{}
	name := func(n string) {
		if !nutName.MatchString(n) {
			errs = append(errs, fmt.Errorf("UPS name %q must be lowercase letters, digits, - or _", n))
		}
		if names[n] {
			errs = append(errs, fmt.Errorf("two UPSes are named %q", n))
		}
		names[n] = true
	}
	lineBreak := func(what string, values ...string) {
		for _, s := range values {
			if strings.ContainsAny(s, "\r\n\x00") {
				errs = append(errs, fmt.Errorf("%s contains a line break", what))
			}
		}
	}
	shutdown := func(n string, after int) {
		if after < 0 || after > 86400 {
			errs = append(errs, fmt.Errorf("shutting %s's server down %d seconds after a power cut is out of range", n, after))
		}
	}
	for _, u := range c.UPS {
		name(u.Name)
		if !nutDriver.MatchString(u.Driver) {
			errs = append(errs, fmt.Errorf("UPS %q has no usable driver", u.Name))
		}
		for _, id := range []string{u.VendorID, u.ProductID} {
			if id != "" && !nutHex.MatchString(id) {
				errs = append(errs, fmt.Errorf("USB id %q of UPS %q is not four hex digits", id, u.Name))
			}
		}
		if u.Port != "" && u.Port != "auto" && !serialPortPattern.MatchString(u.Port) {
			errs = append(errs, fmt.Errorf("UPS %q is plugged into %q, which isn't a serial port", u.Name, u.Port))
		}
		lineBreak(fmt.Sprintf("a setting of UPS %q", u.Name), u.Description, u.Serial, u.SharePassword)
		shutdown(u.Name, u.ShutdownAfter)
	}
	for _, r := range c.Remote {
		name(r.Name)
		if !nutRemote.MatchString(r.RemoteName) {
			errs = append(errs, fmt.Errorf("the name of UPS %q on its server, %q, is not valid", r.Name, r.RemoteName))
		}
		if !validHost(r.Host) {
			errs = append(errs, fmt.Errorf("NUT server %q of UPS %q is not a host name or address", r.Host, r.Name))
		}
		if r.Port < 0 || r.Port > 65535 {
			errs = append(errs, fmt.Errorf("NUT server port %d of UPS %q is out of range", r.Port, r.Name))
		}
		if !nutLogin.MatchString(r.User) {
			errs = append(errs, fmt.Errorf("NUT user %q of UPS %q is not valid", r.User, r.Name))
		}
		if r.Password == "" {
			errs = append(errs, fmt.Errorf("UPS %q has no password to sign in with", r.Name))
		}
		lineBreak(fmt.Sprintf("the password of UPS %q", r.Name), r.Password)
		shutdown(r.Name, r.ShutdownAfter)
	}
	for _, a := range c.Listen {
		if !a.IsValid() || a.Zone() != "" || a.IsMulticast() {
			errs = append(errs, fmt.Errorf("upsd can't listen on %v", a))
		}
	}
	if len(c.UPS)+len(c.Remote) > 0 {
		if c.Password == "" {
			errs = append(errs, errors.New("upsmon has no password to sign in to upsd with"))
		}
		lineBreak("the NUT password", c.Password)
	}
	return errors.Join(errs...)
}

// splitHostPort reads an address people give for a NUT server, with or
// without a port.
func splitHostPort(s string) (string, int, error) {
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		return s, 0, nil
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return "", 0, fmt.Errorf("%q has no usable port", s)
	}
	return host, int(n), nil
}
