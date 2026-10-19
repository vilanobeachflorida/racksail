package dns

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	mdns "github.com/miekg/dns"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The simulated server knows Knot DNS and Unbound: their packages make
// their users and directories, and knotc, keymgr, kzonecheck and
// unbound-checkconf behave as the real ones do for what Racksail asks of
// them, so every DNS flow runs in development and in tests.
func init() {
	sim.RegisterPackage("knot", sim.PackageInfo{
		Version: "3.4.7-1", DownloadBytes: 1 << 20, InstalledBytes: 4 << 20, Units: []string{knotUnit},
		Users: []string{"knot"},
		Dirs: []sim.PackageDir{
			{Path: knotDir, Perm: 0o750, User: "root", Group: "knot"},
			{Path: KnotStorage, Perm: 0o770, User: "knot", Group: "knot"},
		},
	})
	sim.RegisterPackage("unbound", sim.PackageInfo{
		Version: "1.22.0-2", DownloadBytes: 1 << 20, InstalledBytes: 3 << 20, Units: []string{unboundUnit},
		Users: []string{"unbound"},
		Dirs:  []sim.PackageDir{{Path: unboundDir, Perm: 0o755}, {Path: path.Dir(UnboundConfigFile), Perm: 0o755}},
	})
	sim.RegisterProgram(knotcPath, simKnotc)
	sim.RegisterProgram(keymgrPath, simKeymgr)
	sim.RegisterProgram(kzonecheckPath, simKzonecheck)
	sim.RegisterProgram(unboundCheckPath, simUnboundCheck)
}

// knotSim is one simulated server's Knot DNS: the zones it serves and its
// KASP database, which outlives the zones as Knot's does.
type knotSim struct {
	mu      sync.Mutex
	zones   map[string]*simZone
	keys    map[string][]*simKey
	queries float64
}

type simZone struct {
	file       []byte
	serial     uint32
	loaded     bool
	configured bool
	policy     string
	dynamic    map[string][]string
	txn        map[string][]string
	inTxn      bool
}

type simKey struct {
	Tag       uint16 `json:"tag"`
	Algorithm uint8  `json:"algorithm"`
	KSK       bool   `json:"ksk"`
	Publish   int64  `json:"publish"`
	Ready     int64  `json:"ready"`
	Active    int64  `json:"active"`
	Retire    int64  `json:"retire"`
	Remove    int64  `json:"remove"`
	DS        string `json:"ds"`
}

var knotSims sync.Map

func knotOf(m *sim.Machine) *knotSim {
	k, _ := knotSims.LoadOrStore(m, &knotSim{zones: map[string]*simZone{}, keys: map[string][]*simKey{}})
	return k.(*knotSim)
}

func simOut(format string, args ...any) (system.Output, error) {
	return system.Output{Stdout: []byte(fmt.Sprintf(format, args...))}, nil
}

func simFail(format string, args ...any) (system.Output, error) {
	return system.Output{ExitCode: 1, Stderr: []byte("error: " + fmt.Sprintf(format, args...) + "\n")}, nil
}

var algorithmNumbers = map[string]uint8{
	"ecdsap256sha256": mdns.ECDSAP256SHA256, "ecdsap384sha384": mdns.ECDSAP384SHA384, "ed25519": mdns.ED25519,
	"ed448": mdns.ED448, "rsasha256": mdns.RSASHA256, "rsasha512": mdns.RSASHA512,
}

// newSimKey makes a key whose DS record is computed as Knot's would be.
func newSimKey(zone string, alg uint8, ksk bool, now int64) *simKey {
	pub := make([]byte, 64)
	_, _ = rand.Read(pub)
	flags := uint16(256)
	if ksk {
		flags = 257
	}
	key := &mdns.DNSKEY{
		Hdr:   mdns.RR_Header{Name: zone + ".", Rrtype: mdns.TypeDNSKEY, Class: mdns.ClassINET, Ttl: 3600},
		Flags: flags, Protocol: 3, Algorithm: alg, PublicKey: base64.StdEncoding.EncodeToString(pub),
	}
	k := &simKey{Tag: key.KeyTag(), Algorithm: alg, KSK: ksk, Publish: now, Active: now}
	if ksk {
		ds := key.ToDS(mdns.SHA256)
		k.DS = fmt.Sprintf("%s.\t3600\tIN\tDS\t%d %d %d %s", zone, ds.KeyTag, ds.Algorithm, ds.DigestType, strings.ToUpper(ds.Digest))
	}
	return k
}

// simConfig is what the simulation reads of knot.conf: each zone's policy,
// and each policy's algorithm.
type simConfig struct {
	zones      map[string]string
	algorithms map[string]string
}

func readSimConfig(text string) simConfig {
	c := simConfig{zones: map[string]string{}, algorithms: map[string]string{}}
	section, item := "", ""
	for _, line := range strings.Split(text, "\n") {
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
			continue
		case !strings.HasPrefix(line, " "):
			section, item = strings.TrimSuffix(line, ":"), ""
			continue
		}
		key, value, _ := strings.Cut(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- ")), ":")
		value = strings.Trim(strings.TrimSpace(value), `"`)
		switch {
		case section == "zone" && key == "domain":
			item = value
			c.zones[item] = ""
		case section == "zone" && key == "dnssec-policy":
			c.zones[item] = value
		case section == "policy" && key == "id":
			item = value
		case section == "policy" && key == "algorithm":
			c.algorithms[item] = value
		}
	}
	return c
}

func simRunning(ctx context.Context, m *sim.Machine) bool {
	st, err := m.Backend().Units.Status(ctx, knotUnit)
	return err == nil && st.Active()
}

func today() uint32 {
	y, mo, d := time.Now().UTC().Date()
	return uint32((y*10000+int(mo)*100+d)*100 + 1)
}

// sync loads the zones knot.conf names, as a running Knot DNS would have,
// and signs those with a policy, making their keys the first time.
func (k *knotSim) sync(ctx context.Context, m *sim.Machine) {
	conf, _ := m.Backend().Files.ReadFile(ctx, KnotConfigFile, 0)
	c := readSimConfig(string(conf))
	now := time.Now().Unix()
	for name, z := range k.zones {
		if _, ok := c.zones[name]; !ok {
			z.configured = false
		}
	}
	for name, policy := range c.zones {
		z := k.zones[name]
		if z == nil {
			z = &simZone{dynamic: map[string][]string{}}
			k.zones[name] = z
		}
		z.configured, z.policy = true, policy
		if !z.loaded {
			k.load(ctx, m, name, z)
		}
		if policy != "" && len(k.keys[name]) == 0 {
			alg := algorithmNumbers[c.algorithms[policy]]
			k.keys[name] = []*simKey{newSimKey(name, alg, true, now), newSimKey(name, alg, false, now)}
		}
	}
}

// load reads a zone's file, as a reload does; the serial goes up when it
// changed.
func (k *knotSim) load(ctx context.Context, m *sim.Machine, name string, z *simZone) {
	if name == CatalogZone {
		z.loaded = true
		if z.serial == 0 {
			z.serial = today()
		}
		return
	}
	data, err := m.Backend().Files.ReadFile(ctx, zoneFilePath(name), 0)
	if err != nil {
		z.loaded = false
		return
	}
	if !z.loaded || !bytes.Equal(data, z.file) {
		z.serial = max(z.serial+1, today())
	}
	z.file, z.loaded = data, true
	// Loading the file drops changes made to the zone directly.
	z.dynamic = map[string][]string{}
}

// knotcArgs separates knotc's options from its command.
func knotcArgs(args []string) (conf string, cmd []string) {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-c":
			if i+1 < len(args) {
				conf = args[i+1]
				i++
			}
		case "-b", "-f", "--blocking", "--force":
		default:
			return conf, args[i:]
		}
	}
	return conf, nil
}

func simKnotc(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	conf, args := knotcArgs(cmd.Args)
	if len(args) == 0 {
		return simFail("knotc needs a command in the simulator")
	}
	if args[0] == "conf-check" {
		if conf == "" {
			conf = KnotConfigFile
		}
		data, err := m.Backend().Files.ReadFile(ctx, conf, 0)
		if err != nil {
			return simFail("failed to open configuration file '%s' (not exists)", conf)
		}
		if !strings.Contains(string(data), "\nserver:\n") {
			return simFail("config, file '%s', line 1, item 'server' (missing section)", conf)
		}
		return simOut("Configuration is valid\n")
	}
	k := knotOf(m)
	if !simRunning(ctx, m) {
		return simFail("failed to connect to socket '/run/knot/knot.sock' (not exists)")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.sync(ctx, m)
	zoneArg := func() (string, *simZone, bool) {
		if len(args) < 2 {
			return "", nil, false
		}
		name := strings.TrimSuffix(args[1], ".")
		z, ok := k.zones[name]
		return name, z, ok && z.configured
	}
	switch args[0] {
	case "reload":
		return simOut("Reloaded\n")
	case "stats":
		k.queries += 3
		return simOut("server.zone-count = %d\nmod-stats.server-operation[query] = %.0f\nmod-stats.request-protocol[udp4] = %.0f\n",
			len(k.configuredZones()), k.queries, k.queries)
	case "zone-purge":
		name, z, configured := zoneArg()
		if z == nil {
			return simFail("[%s.] (no such zone found)", name)
		}
		if configured {
			return simFail("[%s.] the zone is configured, purge it with +orphan once it isn't", name)
		}
		delete(k.zones, name)
		return simOut("OK\n")
	}
	name, z, ok := zoneArg()
	if !ok {
		return simFail("[%s.] (no such zone found)", name)
	}
	switch args[0] {
	case "zone-status":
		serial := "none"
		if z.loaded {
			serial = strconv.FormatUint(uint64(z.serial), 10)
		}
		if slices.Contains(args, "+serial") {
			return simOut("[%s.] serial: %s\n", name, serial)
		}
		return simOut("[%s.] role: master | serial: %s | transaction: none | freeze: no\n", name, serial)
	case "zone-reload":
		k.load(ctx, m, name, z)
		if !z.loaded {
			return simFail("[%s.] failed to load the zone file", name)
		}
		return simOut("OK\n")
	case "zone-sign", "zone-notify":
		return simOut("OK\n")
	case "zone-key-rollover":
		if z.policy == "" || len(args) < 3 {
			return simFail("[%s.] the zone isn't signed", name)
		}
		k.rollover(name, args[2] == "ksk")
		return simOut("OK\n")
	case "zone-ksk-submitted":
		if !k.submitted(name) {
			return simFail("[%s.] no key-signing key is waiting for its DS record", name)
		}
		return simOut("OK\n")
	case "zone-read":
		owner := ""
		if len(args) >= 3 {
			owner = strings.TrimSuffix(args[2], ".")
		}
		var b strings.Builder
		for o, values := range z.dynamic {
			if owner == "" || o == owner {
				for _, v := range values {
					fmt.Fprintf(&b, "[%s.] %s. 60 TXT %s\n", name, o, v)
				}
			}
		}
		return simOut("%s", b.String())
	case "zone-begin":
		if z.inTxn {
			return simFail("[%s.] a transaction is open already", name)
		}
		z.inTxn, z.txn = true, map[string][]string{}
		for o, v := range z.dynamic {
			z.txn[o] = slices.Clone(v)
		}
		return simOut("OK\n")
	case "zone-set", "zone-unset":
		if !z.inTxn {
			return simFail("[%s.] no transaction is open", name)
		}
		if len(args) < 5 {
			return simFail("[%s.] the record is incomplete", name)
		}
		owner, value := strings.TrimSuffix(args[2], "."), args[len(args)-1]
		if args[0] == "zone-set" {
			if !slices.Contains(z.txn[owner], value) {
				z.txn[owner] = append(z.txn[owner], value)
			}
		} else {
			z.txn[owner] = slices.DeleteFunc(z.txn[owner], func(v string) bool { return v == value })
			if len(z.txn[owner]) == 0 {
				delete(z.txn, owner)
			}
		}
		return simOut("OK\n")
	case "zone-commit":
		if !z.inTxn {
			return simFail("[%s.] no transaction is open", name)
		}
		z.dynamic, z.txn, z.inTxn = z.txn, nil, false
		z.serial++
		return simOut("OK\n")
	case "zone-abort":
		z.txn, z.inTxn = nil, false
		return simOut("OK\n")
	case "zone-backup", "zone-restore":
		dir := ""
		for i, a := range args {
			if a == "+backupdir" && i+1 < len(args) {
				dir = args[i+1]
			}
		}
		if dir == "" {
			return simFail("the backup needs +backupdir")
		}
		return k.backup(ctx, m, name, dir, args[0] == "zone-restore")
	}
	return simFail("knotc %s isn't simulated", args[0])
}

func (k *knotSim) configuredZones() []string {
	var out []string
	for name, z := range k.zones {
		if z.configured {
			out = append(out, name)
		}
	}
	return out
}

// rollover starts a key rollover: a new key-signing key waits for its DS
// record, a new zone-signing key takes over at once.
func (k *knotSim) rollover(zone string, ksk bool) {
	now := time.Now().Unix()
	keys := k.keys[zone]
	alg := uint8(mdns.ECDSAP256SHA256)
	if len(keys) > 0 {
		alg = keys[0].Algorithm
	}
	key := newSimKey(zone, alg, ksk, now)
	if ksk {
		key.Active, key.Ready = 0, now
	} else {
		for _, old := range keys {
			if !old.KSK && old.Remove == 0 {
				old.Retire, old.Remove = now, now
			}
		}
	}
	k.keys[zone] = append(keys, key)
}

// submitted carries a key-signing key rollover on once the DS record is
// at the parent: the new key signs and the old one retires.
func (k *knotSim) submitted(zone string) bool {
	now := time.Now().Unix()
	var ready *simKey
	for _, key := range k.keys[zone] {
		if key.KSK && key.Ready != 0 && key.Active == 0 {
			ready = key
		}
	}
	if ready == nil {
		return false
	}
	for _, key := range k.keys[zone] {
		if key.KSK && key != ready && key.Remove == 0 {
			key.Retire, key.Remove = now, now
		}
	}
	ready.Active = now
	return true
}

func (k *knotSim) backup(ctx context.Context, m *sim.Machine, zone, dir string, restore bool) (system.Output, error) {
	files := m.Backend().Files
	file := path.Join(dir, "keys.json")
	if restore {
		data, err := files.ReadFile(ctx, file, 0)
		if err != nil {
			return simFail("[%s.] the backup at %s can't be read", zone, dir)
		}
		var keys []*simKey
		if err := json.Unmarshal(data, &keys); err != nil {
			return simFail("[%s.] the backup at %s is damaged", zone, dir)
		}
		k.keys[zone] = keys
		return simOut("OK\n")
	}
	data, _ := json.Marshal(k.keys[zone])
	if _, err := files.Stat(ctx, dir); err != nil {
		if err := files.Mkdir(ctx, dir, 0o700, system.Owner{User: "knot", Group: "knot"}); err != nil {
			return simFail("[%s.] can't make %s: %v", zone, dir, err)
		}
	}
	if err := files.WriteFile(ctx, file, data, 0o600, system.Owner{User: "knot", Group: "knot"}); err != nil {
		return simFail("[%s.] can't write the backup: %v", zone, err)
	}
	return simOut("OK\n")
}

func simKeymgr(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	args := cmd.Args
	if len(args) >= 2 && args[0] == "-c" {
		args = args[2:]
	}
	if len(args) < 2 {
		return simFail("keymgr needs a zone and a command")
	}
	zone := strings.TrimSuffix(args[0], ".")
	k := knotOf(m)
	k.mu.Lock()
	defer k.mu.Unlock()
	keys := slices.Clone(k.keys[zone])
	sort.SliceStable(keys, func(i, j int) bool { return keys[i].KSK && !keys[j].KSK })
	var b strings.Builder
	switch args[1] {
	case "list":
		for _, key := range keys {
			yes := map[bool]string{true: "yes", false: "no"}
			fmt.Fprintf(&b, "%x ksk=%s zsk=%s tag=%05d algorithm=%d size=256 public-only=no pre-active=0 publish=%d ready=%d active=%d retire-active=0 retire=%d post-active=0 revoke=0 remove=%d\n",
				key.Tag, yes[key.KSK], yes[!key.KSK], key.Tag, key.Algorithm, key.Publish, key.Ready, key.Active, key.Retire, key.Remove)
		}
	case "ds":
		now := time.Now().Unix()
		for _, key := range keys {
			if key.KSK && (key.Remove == 0 || key.Remove > now) {
				b.WriteString(key.DS + "\n")
			}
		}
	default:
		return simFail("keymgr %s isn't simulated", args[1])
	}
	return simOut("%s", b.String())
}

func simKzonecheck(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	origin, file := "", ""
	for i := 0; i < len(cmd.Args); i++ {
		switch cmd.Args[i] {
		case "-o":
			if i+1 < len(cmd.Args) {
				origin = cmd.Args[i+1]
				i++
			}
		case "-d":
			i++
		default:
			file = cmd.Args[i]
		}
	}
	data, err := m.Backend().Files.ReadFile(ctx, file, 0)
	if err != nil {
		return simFail("failed to open the zone file '%s'", file)
	}
	zp := mdns.NewZoneParser(bytes.NewReader(data), origin+".", file)
	zp.SetIncludeAllowed(false)
	soa := 0
	for rr, ok := zp.Next(); ok; rr, ok = zp.Next() {
		if rr.Header().Rrtype == mdns.TypeSOA {
			soa++
		}
	}
	if err := zp.Err(); err != nil {
		return simFail("[%s.] %v", origin, err)
	}
	if soa != 1 {
		return simFail("[%s.] the zone needs exactly one SOA record", origin)
	}
	return simOut("")
}

func simUnboundCheck(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	data, err := m.Backend().Files.ReadFile(ctx, UnboundConfigFile, 0)
	if err == nil && !strings.Contains(string(data), "server:") {
		return system.Output{ExitCode: 1, Stderr: []byte(UnboundConfigFile + ":1: error: syntax error\n")}, nil
	}
	return simOut("unbound-checkconf: no errors in /etc/unbound/unbound.conf\n")
}
