package home

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Programs the VPN's operations run.
const (
	progNetworkctl = "/usr/bin/networkctl"
	progWG         = "/usr/bin/wg"
)

func init() {
	// The server's private keys are made here and read by networkd: the
	// panel's file operations can neither read them nor put a key of its
	// own in their place, and only these operations and backups reach them.
	// Backups keep them encrypted with the backup key the panel holds, and
	// a restore puts back only the keys a backup holds.
	agent.KeepPrivate(wireGuardDir)
}

// InterfaceInput names a WireGuard interface.
type InterfaceInput struct {
	Interface string `json:"interface" doc:"The interface's name, such as wg0"`
}

// Validate implements agent.Input.
func (in InterfaceInput) Validate() error {
	if !wireGuardIfacePattern.MatchString(in.Interface) {
		return fmt.Errorf("%q isn't a WireGuard interface Racksail sets up", in.Interface)
	}
	return nil
}

// KeyOutput is the public key of the server's private key.
type KeyOutput struct {
	agent.Result
	PublicKey string `json:"publicKey,omitempty" doc:"The public key that goes with the server's private key; empty in a preview of a key not made yet"`
}

// keyOwner is who owns the WireGuard keys: root, with systemd-networkd's
// group, which reads them to set the interface up.
var keyOwner = system.Owner{Group: networkdGroup}

// readServerKey reads an interface's private key, if it has one.
func readServerKey(ctx context.Context, files system.Files, iface string) (WireGuardKey, bool, error) {
	raw, err := files.ReadFile(ctx, ServerKeyPath(iface), 1<<10)
	if errors.Is(err, system.ErrNotFound) {
		return WireGuardKey{}, false, nil
	}
	if err != nil {
		return WireGuardKey{}, false, err
	}
	k, err := ParseWireGuardKey(string(raw))
	if err != nil {
		// A key that doesn't read is kept for someone to look at: making a
		// new one would cut every peer off.
		return WireGuardKey{}, false, fmt.Errorf("%s doesn't hold a WireGuard key: %w", ServerKeyPath(iface), err)
	}
	return k, true, nil
}

// EnsureWireGuardKey makes the server's private key of an interface the
// first time, on the server, and answers with its public key.
var EnsureWireGuardKey = agent.Register(agent.Def[InterfaceInput, KeyOutput]{
	Name:    "home.EnsureWireGuardKey",
	Summary: "Make the VPN server's key",
	Description: "Makes the private key of a WireGuard interface on the server the first time, readable only by root and systemd-networkd, and answers with its public key, " +
		"which peers' configurations carry. The agent's file operations can neither read nor replace the private key. It leaves the server only in its backups, " +
		"encrypted with the backup key, which whoever holds that key can read it from, and a restore puts back only the key a backup holds.",
	Effects: func(in InterfaceInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: ServerKeyPath(in.Interface), Detail: "a new private key"}}
	},
	Run: func(ctx context.Context, env *agent.Env, in InterfaceInput) (KeyOutput, error) {
		files := env.System.Files
		key, ok, err := readServerKey(ctx, files, in.Interface)
		if err != nil {
			return KeyOutput{}, err
		}
		var effects []system.Effect
		if pending, err := dirPending(ctx, files, wireGuardDir, 0o750, keyOwner); err != nil {
			return KeyOutput{}, err
		} else if pending {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "create", Target: wireGuardDir})
		}
		if !ok {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: ServerKeyPath(in.Interface), Detail: "a new private key"})
		}
		if env.Check && !ok {
			return KeyOutput{Result: result(effects)}, nil
		}
		if !env.Check {
			if err := ensureDir(ctx, files, "/etc/racksail", wireGuardDir, 0o750, keyOwner); err != nil {
				return KeyOutput{}, err
			}
			if !ok {
				if key, err = NewWireGuardPrivateKey(); err != nil {
					return KeyOutput{}, err
				}
				if err := files.WriteFile(ctx, ServerKeyPath(in.Interface), []byte(key.String()+"\n"), 0o640, keyOwner); err != nil {
					return KeyOutput{}, err
				}
			}
		}
		pub, err := key.PublicKey()
		if err != nil {
			return KeyOutput{}, err
		}
		return KeyOutput{Result: result(effects), PublicKey: pub.String()}, nil
	},
})

// WireGuardInput is a WireGuard interface with its peers.
type WireGuardInput struct {
	Server WireGuardServer `json:"server" doc:"The interface and its peers"`
}

// Validate implements agent.Input.
func (in WireGuardInput) Validate() error { return in.Server.Check() }

// linkUp reports whether an interface exists, as the kernel lists it.
func linkUp(ctx context.Context, files system.Files, iface string) (bool, error) {
	_, err := files.Stat(ctx, "/sys/class/net/"+iface)
	if errors.Is(err, system.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

func networkctl(ctx context.Context, env *agent.Env, args ...string) error {
	if _, err := env.System.Exec.Run(ctx, system.Command{Path: progNetworkctl, Args: args, Timeout: time.Minute}); err != nil {
		return fmt.Errorf("networkctl %s: %s", strings.Join(args, " "), exitMessage(err))
	}
	return nil
}

// ConfigureWireGuard sets a WireGuard interface up with systemd-networkd.
var ConfigureWireGuard = agent.Register(agent.Def[WireGuardInput, agent.Result]{
	Name:    "home.ConfigureWireGuard",
	Summary: "Configure a VPN interface",
	Description: "Renders a WireGuard interface and its peers as systemd-networkd files of its own, which the network module's configuration leaves alone, " +
		"keeps each peer's preshared key in a file only root and systemd-networkd read, and has networkd set the interface up again when it changed. " +
		"Peers that are gone lose their keys.",
	Sensitive: true,
	Effects: func(in WireGuardInput) []system.Effect {
		return []system.Effect{
			{Type: system.EffectNetwork, Action: "configure", Target: in.Server.Interface, Detail: fmt.Sprintf("%d peers", len(in.Server.Peers))},
			{Type: system.EffectPort, Action: "open", Target: "udp/" + strconv.Itoa(in.Server.Port)},
		}
	},
	Run: func(ctx context.Context, env *agent.Env, in WireGuardInput) (agent.Result, error) {
		s := in.Server
		files := env.System.Files
		rendered, err := s.Render()
		if err != nil {
			return agent.Result{}, err
		}
		var netdev, psks []fileWrite
		network := fileWrite{path: system.NetworkdDir + "/" + s.NetworkName(), data: rendered[s.NetworkName()], mode: 0o644}
		netdev = append(netdev, fileWrite{path: system.NetworkdDir + "/" + s.NetdevName(), data: rendered[s.NetdevName()], mode: 0o644})
		keep := map[string]bool{}
		for _, p := range s.Peers {
			if p.PresharedKey == "" {
				continue
			}
			w := fileWrite{path: PresharedKeyPath(s.Interface, p.ID), data: []byte(p.PresharedKey + "\n"), mode: 0o640, owner: keyOwner}
			psks = append(psks, w)
			keep[w.path] = true
		}
		var effects []system.Effect
		devChanged, netChanged := false, false
		for _, w := range append(netdev, psks...) {
			pending, err := w.pending(ctx, files)
			if err != nil {
				return agent.Result{}, err
			}
			if pending {
				devChanged = true
				effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: w.path})
			}
		}
		var stale []string
		if entries, err := files.ReadDir(ctx, peerKeyDir(s.Interface)); err == nil {
			for _, e := range entries {
				if !keep[e.Path] {
					stale = append(stale, e.Path)
					devChanged = true
					effects = append(effects, system.Effect{Type: system.EffectFile, Action: "remove", Target: e.Path})
				}
			}
		} else if !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		if pending, err := network.pending(ctx, files); err != nil {
			return agent.Result{}, err
		} else if pending {
			netChanged = true
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: network.path})
		}
		up, err := linkUp(ctx, files, s.Interface)
		if err != nil {
			return agent.Result{}, err
		}
		if !up {
			effects = append(effects, system.Effect{Type: system.EffectNetwork, Action: "start", Target: s.Interface})
		} else if devChanged || netChanged {
			effects = append(effects, system.Effect{Type: system.EffectNetwork, Action: "reconfigure", Target: s.Interface})
		}
		if env.Check || len(effects) == 0 {
			return result(effects), nil
		}
		if err := ensureDir(ctx, files, "/etc/racksail", wireGuardDir, 0o750, keyOwner); err != nil {
			return agent.Result{}, err
		}
		if err := ensureDir(ctx, files, "/etc/racksail", peerKeyDir(s.Interface), 0o750, keyOwner); err != nil {
			return agent.Result{}, err
		}
		for _, p := range stale {
			if err := files.RemoveAll(ctx, p); err != nil {
				return agent.Result{}, err
			}
		}
		for _, w := range append(append(netdev, psks...), network) {
			if err := w.write(ctx, files); err != nil {
				return agent.Result{}, err
			}
		}
		// networkd leaves a device it made as it is when its .netdev
		// changes, so a changed one is taken down for networkd to make
		// again; its peers reconnect on their next packet.
		if up && devChanged {
			if err := networkctl(ctx, env, "delete", s.Interface); err != nil {
				return agent.Result{}, err
			}
		}
		if err := networkctl(ctx, env, "reload"); err != nil {
			return agent.Result{}, err
		}
		if up && netChanged && !devChanged {
			if err := networkctl(ctx, env, "reconfigure", s.Interface); err != nil {
				return agent.Result{}, err
			}
		}
		return result(effects), nil
	},
})

// RemoveWireGuard takes a WireGuard interface away, with its keys.
var RemoveWireGuard = agent.Register(agent.Def[InterfaceInput, agent.Result]{
	Name:        "home.RemoveWireGuard",
	Summary:     "Remove a VPN interface",
	Description: "Takes a WireGuard interface down and removes its systemd-networkd files, the server's private key and the peers' preshared keys.",
	Effects: func(in InterfaceInput) []system.Effect {
		return []system.Effect{
			{Type: system.EffectNetwork, Action: "remove", Target: in.Interface},
			{Type: system.EffectFile, Action: "remove", Target: ServerKeyPath(in.Interface), Destructive: true},
		}
	},
	Run: func(ctx context.Context, env *agent.Env, in InterfaceInput) (agent.Result, error) {
		files := env.System.Files
		s := WireGuardServer{Interface: in.Interface}
		var effects []system.Effect
		var gone []string
		for _, p := range []string{system.NetworkdDir + "/" + s.NetdevName(), system.NetworkdDir + "/" + s.NetworkName(), ServerKeyPath(in.Interface), peerKeyDir(in.Interface)} {
			if _, err := files.Stat(ctx, p); err == nil {
				gone = append(gone, p)
				effects = append(effects, system.Effect{Type: system.EffectFile, Action: "remove", Target: p, Destructive: p == ServerKeyPath(in.Interface)})
			} else if !errors.Is(err, system.ErrNotFound) {
				return agent.Result{}, err
			}
		}
		up, err := linkUp(ctx, files, in.Interface)
		if err != nil {
			return agent.Result{}, err
		}
		if up {
			effects = append(effects, system.Effect{Type: system.EffectNetwork, Action: "remove", Target: in.Interface})
		}
		if env.Check || len(effects) == 0 {
			return result(effects), nil
		}
		for _, p := range gone {
			if err := files.RemoveAll(ctx, p); err != nil {
				return agent.Result{}, err
			}
		}
		if up {
			if err := networkctl(ctx, env, "delete", in.Interface); err != nil {
				return agent.Result{}, err
			}
		}
		if err := networkctl(ctx, env, "reload"); err != nil {
			return agent.Result{}, err
		}
		// The directory goes with the last interface.
		if entries, err := files.ReadDir(ctx, wireGuardDir); err == nil && len(entries) == 0 {
			if err := files.Remove(ctx, wireGuardDir); err != nil && !errors.Is(err, system.ErrNotFound) {
				return agent.Result{}, err
			}
		}
		return result(effects), nil
	},
})

// WireGuardState is what wg says of an interface. It never carries a
// private or preshared key.
type WireGuardState struct {
	Up        bool                 `json:"up" doc:"Whether the interface exists"`
	PublicKey string               `json:"publicKey,omitempty" doc:"The server's public key"`
	Port      int                  `json:"port,omitempty" doc:"The port it listens on"`
	Peers     []WireGuardPeerState `json:"peers,omitempty" doc:"Its peers"`
}

// WireGuardPeerState is what wg says of one peer.
type WireGuardPeerState struct {
	PublicKey     string    `json:"publicKey" doc:"The peer's public key"`
	Endpoint      string    `json:"endpoint,omitempty" doc:"Where the peer last connected from"`
	AllowedIPs    []string  `json:"allowedIps,omitempty" doc:"The peer's addresses inside the tunnel"`
	LastHandshake time.Time `json:"lastHandshake,omitzero" doc:"When the peer last completed a handshake"`
	ReceivedBytes int64     `json:"receivedBytes" doc:"Bytes received from the peer"`
	SentBytes     int64     `json:"sentBytes" doc:"Bytes sent to the peer"`
}

// ParseWireGuardDump reads wg show <interface> dump: the interface on the
// first line, then one line per peer, tab-separated. The keys in it are
// left out.
func ParseWireGuardDump(data []byte) (WireGuardState, error) {
	st := WireGuardState{Up: true}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	first := true
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if first {
			if len(f) != 4 {
				return WireGuardState{}, fmt.Errorf("wg's dump starts with %d fields, not 4", len(f))
			}
			st.PublicKey = f[1]
			st.Port, _ = strconv.Atoi(f[2])
			first = false
			continue
		}
		if len(f) != 8 {
			return WireGuardState{}, fmt.Errorf("a peer in wg's dump has %d fields, not 8", len(f))
		}
		if _, err := ParseWireGuardKey(f[0]); err != nil {
			return WireGuardState{}, fmt.Errorf("a peer in wg's dump has no public key: %w", err)
		}
		p := WireGuardPeerState{PublicKey: f[0]}
		if f[2] != "(none)" {
			p.Endpoint = f[2]
		}
		if f[3] != "(none)" && f[3] != "" {
			p.AllowedIPs = strings.Split(f[3], ",")
		}
		if sec, err := strconv.ParseInt(f[4], 10, 64); err == nil && sec > 0 {
			p.LastHandshake = time.Unix(sec, 0).UTC()
		}
		p.ReceivedBytes, _ = strconv.ParseInt(f[5], 10, 64)
		p.SentBytes, _ = strconv.ParseInt(f[6], 10, 64)
		st.Peers = append(st.Peers, p)
	}
	if err := sc.Err(); err != nil {
		return WireGuardState{}, err
	}
	if first {
		return WireGuardState{}, errors.New("wg printed nothing")
	}
	return st, nil
}

// ReadWireGuard asks wg how an interface and its peers are doing.
var ReadWireGuard = agent.Register(agent.Def[InterfaceInput, WireGuardState]{
	Name:        "home.ReadWireGuard",
	Summary:     "Read a VPN interface's peers",
	Description: "Runs wg show <interface> dump and answers with when each peer last connected, from where and how much it sent and received, leaving every key but the public ones out.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in InterfaceInput) (WireGuardState, error) {
		up, err := linkUp(ctx, env.System.Files, in.Interface)
		if err != nil || !up {
			return WireGuardState{}, err
		}
		out, err := env.System.Exec.Run(ctx, system.Command{Path: progWG, Args: []string{"show", in.Interface, "dump"}, Timeout: 15 * time.Second})
		if err != nil {
			if errors.Is(err, system.ErrNotInstalled) {
				return WireGuardState{Up: true}, nil
			}
			return WireGuardState{}, fmt.Errorf("wg show %s: %s", in.Interface, exitMessage(err))
		}
		return ParseWireGuardDump(out.Stdout)
	},
})
