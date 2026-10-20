package home

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// NUTMode is how Network UPS Tools runs on this server.
type NUTMode string

const (
	// NUTStandalone talks to a UPS plugged into this server and serves
	// only this server.
	NUTStandalone NUTMode = "standalone"
	// NUTNetServer also lets other machines on the network watch the UPS.
	NUTNetServer NUTMode = "netserver"
	// NUTNetClient watches a UPS another machine's NUT server talks to.
	NUTNetClient NUTMode = "netclient"
)

// UPSDevice is a UPS the NUT driver talks to.
type UPSDevice struct {
	// Name is the UPS's name in NUT, such as rack.
	Name string
	// Driver is the NUT driver, usbhid-ups for most USB units.
	Driver string
	// Port is where the driver finds the UPS; auto for USB.
	Port        string
	Description string
	// VendorID, ProductID and Serial pick one of several USB units.
	VendorID  string
	ProductID string
	Serial    string
}

// NUTConfig is everything NUT needs on this server. Rendering it is pure;
// the agent writes the files and restarts the services.
type NUTConfig struct {
	Mode NUTMode
	UPS  []UPSDevice
	// Listen are extra addresses upsd listens on in netserver mode, besides
	// the loopback addresses.
	Listen []netip.Addr
	// User and Password are what upsmon signs in to upsd with. The
	// password is the resolved secret, never a reference.
	User     string
	Password string
	// RemoteHost and RemoteUPS name the UPS to watch in netclient mode.
	RemoteHost string
	RemoteUPS  string
	// ShutdownAfter, when above zero, shuts the server down that many
	// seconds after the power goes out instead of waiting for a low battery.
	ShutdownAfter int
	// ShutdownCommand is what upsmon runs to power the server off.
	ShutdownCommand []string
	// EventCommand receives every UPS event and timer, with the event as
	// its last argument, so the panel can raise alerts.
	EventCommand []string
}

var (
	nutName   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	nutDriver = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	nutHex    = regexp.MustCompile(`^[0-9a-fA-F]{4}$`)
	nutHost   = regexp.MustCompile(`^[A-Za-z0-9.:-]{1,253}$`)
)

// nutEvents are the upsmon notifications Racksail forwards.
var nutEvents = []string{"ONLINE", "ONBATT", "LOWBATT", "FSD", "COMMOK", "COMMBAD", "SHUTDOWN", "REPLBATT", "NOCOMM"}

// ShutdownTimer is the upssched timer that shuts the server down after the
// power has been out for ShutdownAfter seconds.
const ShutdownTimer = "onbatt-shutdown"

// Render returns the NUT configuration files by their path.
func (c NUTConfig) Render() (map[string][]byte, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	files := map[string][]byte{
		"/etc/nut/nut.conf":      []byte(fmt.Sprintf("MODE=%s\n", c.Mode)),
		"/etc/nut/upsmon.conf":   c.upsmon(),
		"/etc/nut/upssched.conf": c.upssched(),
	}
	if c.Mode != NUTNetClient {
		files["/etc/nut/ups.conf"] = c.upsConf()
		files["/etc/nut/upsd.conf"] = c.upsdConf()
		files["/etc/nut/upsd.users"] = c.upsdUsers()
	}
	return files, nil
}

func (c NUTConfig) upsConf() []byte {
	var b bytes.Buffer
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
	}
	return b.Bytes()
}

func (c NUTConfig) upsdConf() []byte {
	var b bytes.Buffer
	b.WriteString("LISTEN 127.0.0.1 3493\nLISTEN ::1 3493\n")
	if c.Mode == NUTNetServer {
		for _, a := range c.Listen {
			fmt.Fprintf(&b, "LISTEN %s 3493\n", a)
		}
	}
	return b.Bytes()
}

func (c NUTConfig) upsdUsers() []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "[%s]\n\tpassword = %s\n\tupsmon primary\n", c.User, nutQuote(c.Password))
	return b.Bytes()
}

func (c NUTConfig) upsmon() []byte {
	var b bytes.Buffer
	if c.Mode == NUTNetClient {
		fmt.Fprintf(&b, "MONITOR %s@%s 1 %s %s secondary\n", c.RemoteUPS, c.RemoteHost, c.User, nutQuote(c.Password))
	} else {
		for _, u := range c.UPS {
			fmt.Fprintf(&b, "MONITOR %s@localhost 1 %s %s primary\n", u.Name, c.User, nutQuote(c.Password))
		}
	}
	b.WriteString("MINSUPPLIES 1\n")
	fmt.Fprintf(&b, "SHUTDOWNCMD %s\n", nutQuote(nutCommand(c.ShutdownCommand)))
	fmt.Fprintf(&b, "NOTIFYCMD %s\n", nutQuote("/usr/sbin/upssched"))
	b.WriteString("POLLFREQ 5\nPOLLFREQALERT 5\nHOSTSYNC 15\nDEADTIME 15\nPOWERDOWNFLAG /etc/killpower\nRBWARNTIME 43200\nNOCOMMWARNTIME 300\nFINALDELAY 5\n")
	for _, ev := range nutEvents {
		fmt.Fprintf(&b, "NOTIFYFLAG %s SYSLOG+EXEC\n", ev)
	}
	return b.Bytes()
}

func (c NUTConfig) upssched() []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "CMDSCRIPT %s\n", nutQuote(nutCommand(c.EventCommand)))
	b.WriteString("PIPEFN /run/nut/upssched.pipe\nLOCKFN /run/nut/upssched.lock\n")
	for _, ev := range nutEvents {
		fmt.Fprintf(&b, "AT %s * EXECUTE %s\n", ev, strings.ToLower(ev))
	}
	if c.ShutdownAfter > 0 {
		fmt.Fprintf(&b, "AT ONBATT * START-TIMER %s %d\n", ShutdownTimer, c.ShutdownAfter)
		fmt.Fprintf(&b, "AT ONLINE * CANCEL-TIMER %s\n", ShutdownTimer)
	}
	return b.Bytes()
}

// nutCommand joins an argument vector for the NUT settings that take a
// command line. check refuses arguments that would need shell quoting.
func nutCommand(argv []string) string { return strings.Join(argv, " ") }

// nutQuote writes a value the way NUT's parser reads it back: in double
// quotes, with backslashes and quotes escaped.
func nutQuote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(s) + `"`
}

var nutArg = regexp.MustCompile(`^[A-Za-z0-9/._=+:@-]+$`)

func (c NUTConfig) check() error {
	var errs []error
	switch c.Mode {
	case NUTStandalone, NUTNetServer:
		if len(c.UPS) == 0 {
			errs = append(errs, errors.New("no UPS is set up"))
		}
		names := make([]string, 0, len(c.UPS))
		for _, u := range c.UPS {
			if !nutName.MatchString(u.Name) {
				errs = append(errs, fmt.Errorf("UPS name %q must be lowercase letters, digits, - or _", u.Name))
			}
			if slices.Contains(names, u.Name) {
				errs = append(errs, fmt.Errorf("two UPSes are named %q", u.Name))
			}
			names = append(names, u.Name)
			if !nutDriver.MatchString(u.Driver) {
				errs = append(errs, fmt.Errorf("UPS %q has no usable driver", u.Name))
			}
			for _, id := range []string{u.VendorID, u.ProductID} {
				if id != "" && !nutHex.MatchString(id) {
					errs = append(errs, fmt.Errorf("USB id %q of UPS %q is not four hex digits", id, u.Name))
				}
			}
		}
	case NUTNetClient:
		if !nutHost.MatchString(c.RemoteHost) {
			errs = append(errs, fmt.Errorf("remote NUT server %q is not a host name or address", c.RemoteHost))
		}
		if !nutName.MatchString(c.RemoteUPS) {
			errs = append(errs, fmt.Errorf("remote UPS name %q is not valid", c.RemoteUPS))
		}
	default:
		errs = append(errs, fmt.Errorf("NUT mode %q is not standalone, netserver or netclient", c.Mode))
	}
	if !nutName.MatchString(c.User) {
		errs = append(errs, fmt.Errorf("NUT user %q is not valid", c.User))
	}
	if c.Password == "" {
		errs = append(errs, errors.New("the NUT password is empty"))
	}
	if c.ShutdownAfter < 0 || c.ShutdownAfter > 86400 {
		errs = append(errs, fmt.Errorf("shutting down %s seconds after a power cut is out of range", strconv.Itoa(c.ShutdownAfter)))
	}
	for name, argv := range map[string][]string{"shutdown": c.ShutdownCommand, "event": c.EventCommand} {
		if len(argv) == 0 || !strings.HasPrefix(argv[0], "/") {
			errs = append(errs, fmt.Errorf("the %s command must start with an absolute path", name))
		}
		for _, a := range argv {
			if !nutArg.MatchString(a) {
				errs = append(errs, fmt.Errorf("the %s command has an argument NUT can't pass safely: %q", name, a))
			}
		}
	}
	for _, s := range []string{c.Password, c.RemoteHost} {
		if strings.ContainsAny(s, "\r\n\x00") {
			errs = append(errs, errors.New("a NUT setting contains a line break"))
		}
	}
	for _, u := range c.UPS {
		for _, s := range []string{u.Port, u.Description, u.Serial} {
			if strings.ContainsAny(s, "\r\n\x00") {
				errs = append(errs, fmt.Errorf("a setting of UPS %q contains a line break", u.Name))
			}
		}
	}
	return errors.Join(errs...)
}
