package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// tailscaleScript installs Tailscale, whose devices are what Headscale is
// for, from where people install it. Its own service stays off: the trial's
// devices are services of their own.
const tailscaleScript = `# Installs Tailscale.
set -e
[ ! -x /usr/sbin/tailscaled ] || exit 0
systemctl mask --quiet tailscaled.service
site=https://pkgs.tailscale.com/stable/debian
key=/usr/share/keyrings/tailscale-archive-keyring.gpg
curl --fail --silent --show-error --location --retry 5 --output "$key" "$site/trixie.noarmor.gpg"
echo "deb [signed-by=$key] $site trixie main" >/etc/apt/sources.list.d/tailscale.list
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq -o DPkg::Lock::Timeout=600 </dev/null
apt-get install --yes -qq --no-install-recommends -o DPkg::Lock::Timeout=600 tailscale </dev/null
`

// A trial's devices keep what they are in this directory, each in its own.
const devicesDir = "/var/lib/trial-devices"

// leaveScript stops the devices that another network had.
const leaveScript = `# Forgets the devices there were.
systemctl stop 'trial-device*.service'
rm -rf ` + devicesDir + `
`

// joinScript has a device join the network: a Tailscale of its own, which
// keeps to itself what it would change of the server. It finds Headscale as
// devices at home do, at its name, and trusts the authority that the edge has
// for names which no other certifies. Two devices on one server would talk
// over its loopback interface, so they are told to go through the relay.
const joinScript = `# Has a device join the mesh network.
set -e
name=$1 host=$2 key=$3
dir=` + devicesDir + `/$name
socket=$dir/socket
address=$(ip -4 -oneline route get 10.0.2.2 | sed -n 's/.* src \([0-9.]*\).*/\1/p')
grep -q " $host\$" /etc/hosts || echo "$address $host" >>/etc/hosts
if ! systemctl is-active --quiet "trial-$name.service"; then
	mkdir -p "$dir"
	systemd-run --quiet --collect --unit="trial-$name.service" \
		--setenv=SSL_CERT_FILE=/var/lib/racksail-edge/caddy/pki/authorities/local/root.crt --setenv=TS_DEBUG_ALWAYS_USE_DERP=1 \
		/usr/sbin/tailscaled --tun=userspace-networking --port=0 --no-logs-no-support --statedir="$dir" --socket="$socket"
fi
tries=0
until [ -S "$socket" ]; do
	tries=$((tries + 1))
	[ "$tries" -lt 30 ] || { echo "tailscaled doesn't start"; exit 1; }
	sleep 1
done
tailscale --socket="$socket" up --login-server="https://$host" --auth-key="$key" --hostname="$name" --accept-dns=false --timeout=60s </dev/null
`

// talkScript has a device talk to another: ask for it through the relay, send
// something through the tunnel between them, and connect to the SSH server
// behind the other one.
const talkScript = `# Has a device talk to another.
socket=` + devicesDir + `/$1/socket
tailscale --socket="$socket" ping --until-direct=false --c=1 --timeout=10s "$2" </dev/null || exit 1
tailscale --socket="$socket" ping --tsmp --c=1 --timeout=10s "$2" </dev/null || exit 1
sleep 5 | tailscale --socket="$socket" nc "$2" 22 | head -n 1
`

// meshTrial has devices join the mesh network and talk to each other.
type meshTrial struct {
	*appServer
	// devices are the names of those that joined.
	devices []string
}

// use finds the devices that joined before, with another release of Headscale
// maybe, back on the network, has more join, and all talk to each other.
func (m *meshTrial) use(ctx context.Context, release string) error {
	if err := m.runs(ctx, "racksail-headscale.service", "headscale", release); err != nil {
		return err
	}
	if _, err := m.script(ctx, tailscaleScript); err != nil {
		return fmt.Errorf("installing Tailscale: %w", err)
	}
	more := 1
	if len(m.devices) == 0 {
		if _, err := m.script(ctx, leaveScript); err != nil {
			return err
		}
		more = 2
	}
	if _, err := m.online(ctx); err != nil {
		return err
	}
	for range more {
		if err := m.join(ctx); err != nil {
			return fmt.Errorf("having a device join: %w", err)
		}
	}
	addresses, err := m.online(ctx)
	if err != nil {
		return err
	}
	for i, from := range m.devices {
		to := m.devices[(i+1)%len(m.devices)]
		if err := m.until(ctx, func(ctx context.Context) error {
			said, err := m.script(ctx, talkScript, from, addresses[to])
			if err == nil && !(strings.Contains(said, "via DERP(racksail)") && strings.Contains(said, "via TSMP") && strings.Contains(said, "SSH-2.0-")) {
				err = fmt.Errorf("it hears %s", strings.ReplaceAll(said, "\n", " / "))
			}
			return err
		}); err != nil {
			return fmt.Errorf("having %s talk to %s: %w", from, to, err)
		}
	}
	return nil
}

// join has one more device join the network, with a key from the panel.
func (m *meshTrial) join(ctx context.Context) error {
	mesh, err := only[struct{ Spec struct{ Host string } }](ctx, m.appServer, "/home/meshes")
	if err != nil {
		return err
	}
	user, err := only[struct{ ID string }](ctx, m.appServer, "/home/mesh-users")
	if err != nil {
		return err
	}
	var made struct{ Key struct{ Key string } }
	if err := m.call(ctx, http.MethodPost, "/home/mesh-users/"+user.ID+"/keys", map[string]any{"hours": 1, "reusable": true}, &made); err != nil {
		return err
	}
	name := fmt.Sprintf("device%d", len(m.devices)+1)
	// The edge may still be at the certificate for the name.
	if err := m.until(ctx, func(ctx context.Context) error {
		_, err := m.script(ctx, joinScript, name, mesh.Spec.Host, made.Key.Key)
		return err
	}); err != nil {
		return err
	}
	m.devices = append(m.devices, name)
	return nil
}

// online waits until the panel lists the devices as online, and no others,
// and returns their IPv4 addresses on the network by their names.
func (m *meshTrial) online(ctx context.Context) (map[string]string, error) {
	var out map[string]string
	err := m.until(ctx, func(ctx context.Context) error {
		var now struct {
			Nodes []struct {
				Hostname  string
				Addresses []string
				Online    bool
			}
		}
		if err := m.call(ctx, http.MethodGet, "/home/mesh/nodes", nil, &now); err != nil {
			return err
		}
		out = map[string]string{}
		for _, n := range now.Nodes {
			i := slices.IndexFunc(n.Addresses, func(address string) bool { return strings.Contains(address, ".") })
			if n.Online && i >= 0 {
				out[n.Hostname] = n.Addresses[i]
			}
		}
		for _, name := range m.devices {
			if out[name] == "" {
				return fmt.Errorf("%s isn't online: the panel lists %+v", name, now.Nodes)
			}
		}
		if len(now.Nodes) != len(m.devices) {
			return fmt.Errorf("the panel lists %+v, not the %d devices that joined", now.Nodes, len(m.devices))
		}
		return nil
	})
	return out, err
}
