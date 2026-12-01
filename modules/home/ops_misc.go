package home

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// WakeInput is a machine to wake and where its packet goes.
type WakeInput struct {
	MAC string `json:"mac" doc:"The hardware address of the machine's network card"`
	// SecureOn is the resolved password, never a reference.
	SecureOn  string `json:"secureOn,omitempty" doc:"The SecureOn password the network card wants"`
	Interface string `json:"interface,omitempty" doc:"The server's interface to send on"`
	Broadcast string `json:"broadcast,omitempty" doc:"Where the packet goes; 255.255.255.255 when left out"`
	Port      int    `json:"port" doc:"The UDP port it goes to"`
	Count     int    `json:"count" doc:"How many packets go, a moment apart"`
}

// Validate implements agent.Input.
func (in WakeInput) Validate() error {
	if _, err := in.packet(); err != nil {
		return err
	}
	if in.Count < 1 || in.Count > 5 {
		return fmt.Errorf("send 1 to 5 packets, not %d", in.Count)
	}
	return nil
}

func (in WakeInput) packet() (system.UDPPacket, error) {
	payload, err := system.WakePacket{MAC: in.MAC, SecureOn: in.SecureOn}.Bytes()
	if err != nil {
		return system.UDPPacket{}, err
	}
	to := netip.AddrFrom4([4]byte{255, 255, 255, 255})
	if in.Broadcast != "" {
		if to, err = netip.ParseAddr(in.Broadcast); err != nil || !to.Is4() || to.IsLoopback() {
			return system.UDPPacket{}, fmt.Errorf("%q isn't a broadcast address", in.Broadcast)
		}
	}
	if in.Port < 1 || in.Port > 65535 {
		return system.UDPPacket{}, fmt.Errorf("port %d is out of range", in.Port)
	}
	p := system.UDPPacket{Interface: in.Interface, Address: to, Port: uint16(in.Port), Payload: payload}
	return p, p.Validate()
}

// wakeGap is the pause between a wake-up's packets.
const wakeGap = 100 * time.Millisecond

// SendWake sends a machine its Wake-on-LAN magic packet.
var SendWake = agent.Register(agent.Def[WakeInput, WakeOutput]{
	Name:    "home.SendWake",
	Summary: "Wake a machine on the network",
	Description: "Broadcasts a machine's Wake-on-LAN magic packet over UDP on the local network, a few times a moment apart, as network cards can miss one. " +
		"It changes nothing on this server.",
	Sensitive: true,
	Run: func(ctx context.Context, env *agent.Env, in WakeInput) (WakeOutput, error) {
		p, err := in.packet()
		if err != nil {
			return WakeOutput{}, err
		}
		out := WakeOutput{Address: fmt.Sprintf("%s:%d", p.Address, p.Port)}
		if env.Check {
			return out, nil
		}
		sender, ok := env.System.Network.(system.PacketSender)
		if !ok {
			return WakeOutput{}, fmt.Errorf("the %s backend can't send packets: %w", env.System.Name, system.ErrInvalid)
		}
		for i := range in.Count {
			if i > 0 {
				select {
				case <-ctx.Done():
					return out, ctx.Err()
				case <-time.After(wakeGap):
				}
			}
			if err := sender.SendUDP(ctx, p); err != nil {
				return out, err
			}
			out.Sent++
		}
		return out, nil
	},
})

// progSensors is lm-sensors' program.
const progSensors = "/usr/bin/sensors"

// SensorReadings are what the server's sensors say.
type SensorReadings struct {
	Installed bool                   `json:"installed" doc:"Whether lm-sensors is installed"`
	Readings  []system.SensorReading `json:"readings" doc:"Every sensor's reading, by chip and name"`
}

// ReadSensors reads the hardware sensors with lm-sensors.
var ReadSensors = agent.Register(agent.Def[NoInput, SensorReadings]{
	Name:    "home.ReadSensors",
	Summary: "Read the hardware sensors",
	Description: "Runs sensors -j and answers with every temperature, fan, voltage, current, power and energy reading the chips report, with the limits they report. " +
		"It says so when lm-sensors isn't installed, which setting the sensors up does.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, _ NoInput) (SensorReadings, error) {
		out := SensorReadings{Readings: []system.SensorReading{}}
		if _, err := env.System.Files.Stat(ctx, progSensors); errors.Is(err, system.ErrNotFound) {
			installed, err := env.System.Packages.Installed(ctx, "lm-sensors")
			if err != nil || len(installed) == 0 {
				return out, err
			}
		}
		res, err := env.System.Exec.Run(ctx, system.Command{Path: progSensors, Args: []string{"-j"}, Timeout: 30 * time.Second})
		if err != nil {
			var exit *system.ExitError
			// sensors exits with 1 when no chip has a driver, which a
			// virtual machine often doesn't.
			if errors.As(err, &exit) && exit.ExitCode == 1 && len(res.Stdout) == 0 {
				out.Installed = true
				return out, nil
			}
			if errors.Is(err, system.ErrNotFound) {
				return out, nil
			}
			return out, fmt.Errorf("sensors: %s", exitMessage(err))
		}
		readings, err := system.ParseSensorsJSON(res.Stdout)
		if err != nil {
			return out, err
		}
		out.Installed = true
		if readings != nil {
			out.Readings = readings
		}
		return out, nil
	},
})

// addressServices are where the agent asks which address the internet sees
// it at, for each family; each answers with the address and nothing else.
// The second of each is asked when the first doesn't answer.
var addressServices = map[int][]string{
	4: {"https://ipv4.icanhazip.com/", "https://api.ipify.org/"},
	6: {"https://ipv6.icanhazip.com/", "https://api6.ipify.org/"},
}

// AddressInput asks for one family's public address.
type AddressInput struct {
	Family int `json:"family" enum:"4,6" doc:"4 for the IPv4 address, 6 for the IPv6 one"`
}

// Validate implements agent.Input.
func (in AddressInput) Validate() error {
	if _, ok := addressServices[in.Family]; !ok {
		return fmt.Errorf("family %d isn't 4 or 6", in.Family)
	}
	return nil
}

// PublicAddress is the address the internet sees this server at.
type PublicAddress struct {
	Address string `json:"address,omitempty" doc:"The address, when one was found"`
	// CarrierNAT says the address is the carrier's own, shared with its
	// other customers.
	CarrierNAT bool   `json:"carrierNat,omitempty" doc:"Whether the address is in the range carriers use for their own NAT"`
	Error      string `json:"error,omitempty" doc:"Why no address was found, such as a connection without IPv6, in English"`
	// Code and Params let screens say Error in the person's language.
	Code   i18n.Code      `json:"code,omitempty" doc:"The error code that translates the error"`
	Params map[string]any `json:"params,omitempty" doc:"The values the code's message names"`
	Source string         `json:"source,omitempty" doc:"The service that answered"`
}

// Problem is why no address was found, as an error a status can show.
func (a PublicAddress) Problem() *i18n.Error {
	if a.Code == "" {
		return ErrAddressUnusable.New()
	}
	return &i18n.Error{Code: a.Code, Status: http.StatusBadGateway, Message: a.Error, Params: a.Params}
}

// lookupFailed is the answer when no service gave a usable address: what
// the last one answered or, when it couldn't be reached, that none could.
func lookupFailed(family int, last error) PublicAddress {
	e := ErrAddressUnreached.Wrap(last, "family", strconv.Itoa(family))
	if errors.As(last, new(*i18n.Error)) {
		e = i18n.From(last)
	}
	return PublicAddress{Error: e.Message, Code: e.Code, Params: e.Params}
}

// LookupAddress asks an address echo service which address the internet
// sees this server at.
var LookupAddress = agent.Register(agent.Def[AddressInput, PublicAddress]{
	Name:    "home.LookupAddress",
	Summary: "Find the server's public address",
	Description: "Asks an address echo service over HTTPS, icanhazip.com or else ipify.org, which IPv4 or IPv6 address the internet sees this server at, " +
		"and refuses answers the internet couldn't reach, flagging an address behind the carrier's own NAT.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in AddressInput) (PublicAddress, error) {
		var last error
		for _, url := range addressServices[in.Family] {
			body, err := fetchSmall(ctx, env, url)
			if err != nil {
				last = err
				continue
			}
			addr, err := ParsePublicIP(body, in.Family, env.System.Name == "sim")
			if errors.Is(err, errCarrierNAT) {
				return PublicAddress{Address: addr.String(), CarrierNAT: true, Source: url}, nil
			}
			if err != nil {
				last = err
				continue
			}
			return PublicAddress{Address: addr.String(), Source: url}, nil
		}
		return lookupFailed(in.Family, last), nil
	},
})

// fetchSmall downloads an answer of at most 256 bytes.
func fetchSmall(ctx context.Context, env *agent.Env, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	r, err := env.System.Packages.Fetch(ctx, url)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	body, err := io.ReadAll(io.LimitReader(r, 257))
	if err != nil {
		return nil, err
	}
	if len(body) > 256 {
		return nil, fmt.Errorf("%s answered with more than an address: %w", url, system.ErrTooLarge)
	}
	return body, nil
}
