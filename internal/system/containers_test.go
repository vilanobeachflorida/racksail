package system

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"
)

func TestParseImageRef(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	for _, c := range []struct {
		in, full, familiar string
	}{
		{"nginx", "docker.io/library/nginx:latest", "nginx"},
		{"nginx:1.27", "docker.io/library/nginx:1.27", "nginx:1.27"},
		{"jellyfin/jellyfin:10.10", "docker.io/jellyfin/jellyfin:10.10", "jellyfin/jellyfin:10.10"},
		{"ghcr.io/home-assistant/home-assistant:stable", "ghcr.io/home-assistant/home-assistant:stable", "ghcr.io/home-assistant/home-assistant:stable"},
		{"localhost:5000/tools/app", "localhost:5000/tools/app:latest", "localhost:5000/tools/app"},
		{"redis@" + digest, "docker.io/library/redis@" + digest, "redis@" + digest},
		{"postgres:17@" + digest, "docker.io/library/postgres:17@" + digest, "postgres:17@" + digest},
	} {
		r, err := ParseImageRef(c.in)
		if err != nil {
			t.Errorf("%s: %v", c.in, err)
			continue
		}
		if r.String() != c.full || r.Familiar() != c.familiar {
			t.Errorf("%s = %q, familiar %q; want %q, %q", c.in, r.String(), r.Familiar(), c.full, c.familiar)
		}
	}
	for _, bad := range []string{"", "Nginx", "nginx:", "nginx@sha256:short", "a b", "-x", "nginx:tag with space", strings.Repeat("a", 600)} {
		if _, err := ParseImageRef(bad); err == nil {
			t.Errorf("%q was taken for an image", bad)
		}
	}
}

func jellyfinSpec() ContainerSpec {
	return ContainerSpec{
		Name: "jellyfin", Image: "docker.io/jellyfin/jellyfin:10.10",
		Env:     []string{"TZ=UTC"},
		Labels:  map[string]string{LabelOwner: "app_01jq0000000000000000000001"},
		Ports:   []PortBinding{{HostPort: 8096, ContainerPort: 8096, Protocol: "tcp"}},
		Mounts:  []ContainerMount{{Type: "bind", Source: "/srv/racksail/apps/jellyfin/config", Target: "/config"}},
		Network: "racksail", Networks: []NetworkAttachment{{Network: "racksail", Aliases: []string{"films"}}},
		Devices: []string{"/dev/dri"}, Restart: "unless-stopped",
		Health: &HealthCheck{Test: []string{"CMD-SHELL", "curl -f localhost:8096"}, Interval: 30 * time.Second},
	}
}

func TestContainerSpecValidate(t *testing.T) {
	if err := jellyfinSpec().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*ContainerSpec){
		"no name":             func(s *ContainerSpec) { s.Name = "" },
		"a name with a slash": func(s *ContainerSpec) { s.Name = "a/b" },
		"no image":            func(s *ContainerSpec) { s.Image = "" },
		"a port without protocol": func(s *ContainerSpec) {
			s.Ports = []PortBinding{{HostPort: 80, ContainerPort: 80}}
		},
		"a relative mount":        func(s *ContainerSpec) { s.Mounts[0].Source = "config" },
		"a mount of the root":     func(s *ContainerSpec) { s.Mounts[0].Source = "/" },
		"a device outside /dev":   func(s *ContainerSpec) { s.Devices = []string{"/etc/shadow"} },
		"an unknown restart":      func(s *ContainerSpec) { s.Restart = "sometimes" },
		"a variable without name": func(s *ContainerSpec) { s.Env = []string{"=x"} },
	} {
		s := jellyfinSpec()
		change(&s)
		if err := s.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestContainerSpecHash(t *testing.T) {
	a, b := jellyfinSpec(), jellyfinSpec()
	if a.Hash() != b.Hash() {
		t.Fatal("the same settings hash differently")
	}
	b.Env = append(b.Env, "EXTRA=1")
	if a.Hash() == b.Hash() {
		t.Error("other variables hash the same")
	}
	// Labels are listed in any order.
	c := jellyfinSpec()
	c.Labels = map[string]string{"z": "1", LabelOwner: "app_01jq0000000000000000000001"}
	d := jellyfinSpec()
	d.Labels = map[string]string{LabelOwner: "app_01jq0000000000000000000001", "z": "1"}
	if c.Hash() != d.Hash() {
		t.Error("the order of labels changes the hash")
	}
}

func indentJSON(t *testing.T, raw []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := json.Indent(&out, raw, "", "  "); err != nil {
		t.Fatal(err)
	}
	return append(out.Bytes(), '\n')
}

func TestContainerCreateBodyGolden(t *testing.T) {
	s := jellyfinSpec()
	s.Networks = append(s.Networks, NetworkAttachment{Network: "lan", IPv4: "192.168.1.40"})
	body, err := s.CreateBody("sha256:" + strings.Repeat("c", 64))
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "container-create.json", indentJSON(t, body))
	if first := s.FirstNetwork(); first == nil || first.Network != "racksail" {
		t.Errorf("first network = %+v", first)
	}
	if later := s.LaterNetworks(); len(later) != 1 || later[0].Network != "lan" {
		t.Errorf("later networks = %+v", later)
	}
}

func TestNetworkCreateBodyGolden(t *testing.T) {
	n := ContainerNetworkSpec{
		Name: "lan", Driver: "macvlan", IPv6: true,
		Subnets: []NetworkSubnet{
			{Subnet: "192.168.1.0/24", Gateway: "192.168.1.1", IPRange: "192.168.1.192/27"},
			{Subnet: "fd00:1::/64", Gateway: "fd00:1::1"},
		},
		Options: map[string]string{"parent": "br0", "macvlan_mode": "bridge"},
		Labels:  map[string]string{LabelOwner: "cnet_01jq0000000000000000000001"},
	}
	if err := n.Validate(); err != nil {
		t.Fatal(err)
	}
	body, err := n.CreateBody()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "network-create.json", indentJSON(t, body))
	info := NetworkInfo{Name: "lan", Driver: "macvlan", IPv6: true, Subnets: n.Subnets, Options: n.Options, Labels: n.Labels}
	if !n.Matches(info) {
		t.Error("the network doesn't match what the engine reports of it")
	}
	info.Options = map[string]string{"parent": "eth0", "macvlan_mode": "bridge"}
	if n.Matches(info) {
		t.Error("a network on another parent matches")
	}
	for name, bad := range map[string]ContainerNetworkSpec{
		"no name":        {Driver: "bridge"},
		"overlay":        {Name: "x", Driver: "overlay"},
		"a bad subnet":   {Name: "x", Driver: "bridge", Subnets: []NetworkSubnet{{Subnet: "300.1.1.0/24"}}},
		"a bad gateway":  {Name: "x", Driver: "bridge", Subnets: []NetworkSubnet{{Subnet: "10.0.0.0/24", Gateway: "10.0.1.1"}}},
		"a bad ip range": {Name: "x", Driver: "bridge", Subnets: []NetworkSubnet{{Subnet: "10.0.0.0/24", IPRange: "10.0.5.0/28"}}},
	} {
		if err := bad.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestEngineRefs(t *testing.T) {
	for _, c := range []struct {
		ref    EngineRef
		socket string
		name   string
	}{
		{EngineRef{Runtime: RuntimeDocker}, "/run/docker.sock", "docker"},
		{EngineRef{Runtime: RuntimePodman}, "/run/podman/podman.sock", "podman"},
		{EngineRef{Runtime: RuntimePodman, User: "acme", UID: 20001}, "/run/user/20001/podman/podman.sock", "podman:acme"},
	} {
		if err := c.ref.Validate(); err != nil {
			t.Errorf("%+v: %v", c.ref, err)
		}
		if c.ref.Socket() != c.socket || c.ref.String() != c.name {
			t.Errorf("%+v: socket %s, name %s", c.ref, c.ref.Socket(), c.ref.String())
		}
	}
	for _, bad := range []EngineRef{{}, {Runtime: "lxc"}, {Runtime: RuntimeDocker, User: "acme", UID: 20001}, {Runtime: RuntimePodman, User: "../x", UID: 1}, {Runtime: RuntimeDocker, UID: 1000}} {
		if err := bad.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v was taken: %v", bad, err)
		}
	}
}

// namedUsers are the users a machine has, by name, for looking them up.
type namedUsers struct {
	Users
	users map[string]User
}

func (n namedUsers) LookupUser(_ context.Context, name string) (User, error) {
	if u, ok := n.users[name]; ok {
		return u, nil
	}
	return User{}, fmt.Errorf("user %s: %w", name, ErrNotFound)
}

// An account's engine is named by its user and reached with the user's ID,
// which only the machine tells: it says where the socket is and who must
// listen on it.
func TestEngineRefsReachedByAccountsIDs(t *testing.T) {
	ctx := context.Background()
	acme := EngineRef{Runtime: RuntimePodman, User: "acme", UID: 20001}
	for _, e := range []EngineRef{{Runtime: RuntimeDocker}, {Runtime: RuntimePodman}, acme} {
		if err := e.Reachable(); err != nil {
			t.Errorf("%+v: %v", e, err)
		}
	}
	for _, bad := range []EngineRef{{Runtime: RuntimePodman, User: "acme"}, {Runtime: RuntimePodman, User: "root"}, {Runtime: RuntimePodman, User: "acme", UID: AccountUIDMax + 1}} {
		if err := bad.Reachable(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v is reached: %v", bad, err)
		}
	}
	if err := (EngineRef{Runtime: RuntimePodman, User: "acme"}).ValidateNamed(); err != nil {
		t.Errorf("an account's engine by name: %v", err)
	}
	if err := acme.ValidateNamed(); !errors.Is(err, ErrInvalid) {
		t.Errorf("an account's engine with an ID given: %v", err)
	}

	users := namedUsers{users: map[string]User{
		"acme":     {Name: "acme", UID: 20001},
		"root":     {Name: "root"},
		"postgres": {Name: "postgres", UID: 999, System: true},
		"admin":    {Name: "admin", UID: 1000},
		"daemon":   {Name: "daemon", UID: 20005, System: true},
	}}
	got, err := ResolveEngine(ctx, users, EngineRef{Runtime: RuntimePodman, User: "acme"})
	if err != nil || got != acme {
		t.Errorf("acme's engine: %+v, %v", got, err)
	}
	if got, err := ResolveEngine(ctx, users, acme); err != nil || got != acme {
		t.Errorf("acme's engine with its ID: %+v, %v", got, err)
	}
	if got, err := ResolveEngine(ctx, users, EngineRef{Runtime: RuntimeDocker}); err != nil || got != (EngineRef{Runtime: RuntimeDocker}) {
		t.Errorf("the server's engine: %+v, %v", got, err)
	}
	// Root's runtime directory, a system user's or another user's is no
	// account's engine.
	for _, bad := range []EngineRef{
		{Runtime: RuntimePodman, User: "root"}, {Runtime: RuntimePodman, User: "postgres"},
		{Runtime: RuntimePodman, User: "admin"}, {Runtime: RuntimePodman, User: "daemon"},
		{Runtime: RuntimePodman, User: "acme", UID: 20002},
	} {
		if got, err := ResolveEngine(ctx, users, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v resolves to %+v: %v", bad, got, err)
		}
	}
	if _, err := ResolveEngine(ctx, users, EngineRef{Runtime: RuntimePodman, User: "ghost"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("a user who isn't there: %v", err)
	}
}

func TestCheckSocketStep(t *testing.T) {
	const account = 20001
	for _, c := range []struct {
		name   string
		mode   fs.FileMode
		uid    int
		socket bool
		want   string
	}{
		{"root's directory", fs.ModeDir | 0o755, 0, false, ""},
		{"the account's directory", fs.ModeDir | 0o700, account, false, ""},
		{"the account's socket", fs.ModeSocket | 0o660, account, true, ""},
		{"a link on the way", fs.ModeSymlink | 0o777, account, false, "symbolic link"},
		{"a link as the socket", fs.ModeSymlink | 0o777, account, true, "symbolic link"},
		{"a file as the socket", 0o600, account, true, "isn't a socket"},
		{"root's socket", fs.ModeSocket | 0o660, 0, true, "not to the engine's user"},
		{"a file on the way", 0o644, 0, false, "isn't a directory"},
		{"another account's directory", fs.ModeDir | 0o755, account + 1, false, "could swap"},
		{"a directory everyone writes in", fs.ModeDir | fs.ModeSticky | 0o777, 0, false, "written by others"},
		{"a directory its group writes in", fs.ModeDir | 0o770, account, false, "written by others"},
	} {
		err := CheckSocketStep("/run/user/20001/podman", c.mode, c.uid, 0, account, c.socket)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.want != "" && (!errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	// The server's engines' way is root's alone.
	if err := CheckSocketStep("/run", fs.ModeDir|0o755, account, 0, 0, false); !errors.Is(err, ErrInvalid) {
		t.Errorf("an account's directory on the way to the server's engine: %v", err)
	}
}

func TestCheckEnginePeer(t *testing.T) {
	if err := CheckEnginePeer("/run/user/20001/podman/podman.sock", 20001, 20001); err != nil {
		t.Errorf("the account's own Podman: %v", err)
	}
	if err := CheckEnginePeer("/run/user/20001/podman/podman.sock", 0, 20001); !errors.Is(err, ErrInvalid) {
		t.Errorf("an engine running as root behind an account's socket: %v", err)
	}
	if err := CheckEnginePeer("/run/docker.sock", 20001, 0); !errors.Is(err, ErrInvalid) {
		t.Errorf("an account's process behind the server's socket: %v", err)
	}
}
