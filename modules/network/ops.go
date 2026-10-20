package network

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The network module's own agent operations.

// countryCacheFile is where the agent keeps the registries' networks by
// country, and countryLoadedFile what it last loaded into the firewall.
const (
	countryDir        = system.AgentStateDir + "/network"
	countryCacheFile  = countryDir + "/countries.json"
	countryLoadedFile = countryDir + "/countries-loaded.json"
	// countryVersionFile says when the cache was written, and
	// countryBlockedFile holds the blocked countries' networks worked out
	// from it, so blocking them again, as every time the firewall is
	// applied, reads neither the cache nor merges its networks.
	countryVersionFile = countryDir + "/countries-version.json"
	countryBlockedFile = countryDir + "/countries-blocked.json"
	// maxCountryCache bounds reading the cache back.
	maxCountryCache = 256 << 20
	// maxCountryBlocked bounds reading the blocked networks back.
	maxCountryBlocked = 64 << 20
)

// countryVersion is when the cache was written.
type countryVersion struct {
	UpdatedAt string `json:"updatedAt"`
}

// countryBlocked is what blocking some countries takes, as worked out from
// one version of the cache.
type countryBlocked struct {
	Countries []string       `json:"countries"`
	UpdatedAt string         `json:"updatedAt"`
	V4        []string       `json:"v4,omitempty"`
	V6        []string       `json:"v6,omitempty"`
	Blocked   map[string]int `json:"blocked,omitempty"`
	Missing   []string       `json:"missing,omitempty"`
}

// RefreshCountryDataResult is what refreshing the country lists found.
type RefreshCountryDataResult struct {
	agent.Result
	UpdatedAt  time.Time          `json:"updatedAt" doc:"When the lists were read"`
	Registries []string           `json:"registries" doc:"The registries whose lists are kept"`
	Sizes      map[string]IPCount `json:"sizes" doc:"How many IPv4 and IPv6 networks each country has"`
	// Failed are registries whose list couldn't be downloaded this time;
	// what was kept of them before stays.
	Failed map[string]string `json:"failed,omitempty" doc:"Registries whose list couldn't be downloaded, with why; what was kept of them before stays"`
}

// RefreshCountryData downloads the five regional internet registries'
// statistics files, checks each against the checksum published beside it,
// and keeps every country's networks for SyncCountrySets.
var RefreshCountryData = agent.Register(agent.Def[agent.Empty, RefreshCountryDataResult]{
	Name:    "network.RefreshCountryData",
	Summary: "Download the countries' address lists",
	Description: "Downloads the statistics files of AFRINIC, APNIC, ARIN, LACNIC and the RIPE NCC, checks each against its published MD5 checksum, " +
		"and keeps the networks each country holds in the agent's state, for SyncCountrySets. A registry that can't be reached keeps what was " +
		"downloaded from it before.",
	Effects: func(agent.Empty) []system.Effect {
		var out []system.Effect
		for _, r := range Registries {
			out = append(out, system.Effect{Type: system.EffectDownload, Action: "download", Target: r.URL})
		}
		return append(out, system.Effect{Type: system.EffectFile, Action: "write", Target: countryCacheFile})
	},
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (RefreshCountryDataResult, error) {
		var res RefreshCountryDataResult
		if env.Check {
			res.Result = agent.Changed(system.Effect{Type: system.EffectFile, Action: "write", Target: countryCacheFile})
			return res, nil
		}
		cache, err := readCountryCache(ctx, env.System.Files)
		if err != nil {
			return res, err
		}
		failed := map[string]string{}
		for _, r := range Registries {
			d, err := fetchDelegations(ctx, env.System.Packages, r)
			if err != nil {
				failed[r.Name] = err.Error()
				continue
			}
			cache.Registries[r.Name] = d
		}
		if len(cache.Registries) == 0 {
			names := slices.Sorted(maps.Keys(failed))
			return res, fmt.Errorf("no registry's list could be downloaded: %s", failed[names[0]])
		}
		now := time.Now().UTC()
		cache.UpdatedAt = now.Format(time.RFC3339)
		data, err := json.Marshal(cache)
		if err != nil {
			return res, err
		}
		if err := ensureDir(ctx, env.System.Files, countryDir); err != nil {
			return res, err
		}
		if err := env.System.Files.WriteFile(ctx, countryCacheFile, data, 0o600, system.Owner{}); err != nil {
			return res, err
		}
		if err := writeJSON(ctx, env.System.Files, countryVersionFile, countryVersion{UpdatedAt: cache.UpdatedAt}); err != nil {
			return res, err
		}
		res.Result = agent.Changed(system.Effect{Type: system.EffectFile, Action: "write", Target: countryCacheFile})
		res.UpdatedAt, res.Registries, res.Sizes = now, slices.Sorted(maps.Keys(cache.Registries)), cache.Sizes()
		if len(failed) > 0 {
			res.Failed = failed
		}
		return res, nil
	},
})

// fetchDelegations downloads one registry's file and its checksum.
func fetchDelegations(ctx context.Context, pkgs system.Packages, r Registry) (*Delegations, error) {
	data, err := fetch(ctx, pkgs, r.URL, maxDelegationFile)
	if err != nil {
		return nil, err
	}
	sum, err := fetch(ctx, pkgs, r.MD5, 4<<10)
	if err != nil {
		return nil, err
	}
	if err := CheckMD5(data, trimSpace(sum)); err != nil {
		return nil, err
	}
	d, err := ParseDelegations(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if d.Registry != r.Name {
		return nil, fmt.Errorf("%s's file says it is %s's", r.Name, d.Registry)
	}
	return d, nil
}

func fetch(ctx context.Context, pkgs system.Packages, url string, limit int64) ([]byte, error) {
	rc, err := pkgs.Fetch(ctx, url)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", url, limit)
	}
	return data, nil
}

func readCountryCache(ctx context.Context, files system.Files) (*CountryCache, error) {
	cache := &CountryCache{Registries: map[string]*Delegations{}}
	data, err := files.ReadFile(ctx, countryCacheFile, maxCountryCache)
	if errors.Is(err, system.ErrNotFound) {
		return cache, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, cache); err != nil {
		return nil, fmt.Errorf("reading the country lists: %w", err)
	}
	if cache.Registries == nil {
		cache.Registries = map[string]*Delegations{}
	}
	return cache, nil
}

// writeJSON keeps a small file of the agent's network state.
func writeJSON(ctx context.Context, files system.Files, path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := ensureDir(ctx, files, countryDir); err != nil {
		return err
	}
	return files.WriteFile(ctx, path, data, 0o600, system.Owner{})
}

// readJSON reads a small file of the agent's network state; ok is false
// when it isn't there or doesn't read.
func readJSON(ctx context.Context, files system.Files, path string, limit int64, v any) bool {
	data, err := files.ReadFile(ctx, path, limit)
	return err == nil && json.Unmarshal(data, v) == nil
}

// blockedNetworks works out the networks of the countries given, from the
// blocked networks kept when they were worked out from the same version of
// the cache, or else from the cache, which is kept for the next time.
func blockedNetworks(ctx context.Context, files system.Files, countries []string, check bool) (countryBlocked, error) {
	var version countryVersion
	var kept countryBlocked
	if readJSON(ctx, files, countryVersionFile, 4<<10, &version) && version.UpdatedAt != "" &&
		readJSON(ctx, files, countryBlockedFile, maxCountryBlocked, &kept) &&
		kept.UpdatedAt == version.UpdatedAt && slices.Equal(kept.Countries, countries) {
		return kept, nil
	}
	cache, err := readCountryCache(ctx, files)
	if err != nil {
		return countryBlocked{}, err
	}
	out := countryBlocked{Countries: countries, UpdatedAt: cache.UpdatedAt, Blocked: map[string]int{}}
	var want4, want6 []string
	for _, cc := range countries {
		v4, v6 := cache.Networks(cc)
		if len(v4)+len(v6) == 0 {
			out.Missing = append(out.Missing, cc)
			continue
		}
		out.Blocked[cc] = len(v4) + len(v6)
		want4, want6 = append(want4, v4...), append(want6, v6...)
	}
	out.V4, out.V6 = mergeAll4(want4), mergeAll6(want6)
	if !check && cache.UpdatedAt != "" {
		if version.UpdatedAt != cache.UpdatedAt {
			if err := writeJSON(ctx, files, countryVersionFile, countryVersion{UpdatedAt: cache.UpdatedAt}); err != nil {
				return out, err
			}
		}
		if err := writeJSON(ctx, files, countryBlockedFile, out); err != nil {
			return out, err
		}
	}
	return out, nil
}

func ensureDir(ctx context.Context, files system.Files, dir string) error {
	if _, err := files.Stat(ctx, dir); err == nil {
		return nil
	}
	for _, d := range []string{system.AgentStateDir, dir} {
		if err := files.Mkdir(ctx, d, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			return err
		}
	}
	return nil
}

// SyncCountrySetsInput lists the countries to block.
type SyncCountrySetsInput struct {
	Countries []string `json:"countries" doc:"The countries to block, by ISO 3166 code" example:"[\"KP\"]"`
}

// Validate implements agent.Input.
func (in SyncCountrySetsInput) Validate() error {
	if len(in.Countries) > 300 {
		return fmt.Errorf("give at most 300 countries")
	}
	for _, c := range in.Countries {
		if !countryPattern.MatchString(c) {
			return fmt.Errorf("%q isn't a two-letter country code", c)
		}
	}
	return nil
}

// SyncCountrySetsResult is what blocking countries did.
type SyncCountrySetsResult struct {
	agent.Result
	Blocked map[string]int `json:"blocked,omitempty" doc:"How many networks are blocked for each country"`
	Missing []string       `json:"missing,omitempty" doc:"Countries the lists have no networks for"`
	// UpdatedAt is when the lists used were downloaded.
	UpdatedAt string `json:"updatedAt,omitempty" doc:"When the lists used were downloaded"`
}

// countryLoaded is what SyncCountrySets last put in the firewall.
type countryLoaded struct {
	Hash string `json:"hash"`
}

// countrySets are the firewall's sets blocked countries' networks go in.
var countrySets = [2]system.SetRef{system.FirewallSet("block_"+countrySet, false), system.FirewallSet("block_"+countrySet, true)}

// SyncCountrySets fills the firewall's set of blocked countries' networks
// from the lists RefreshCountryData kept. Applying the firewall's rules anew
// carries the set's networks over, so only this changes them.
var SyncCountrySets = agent.Register(agent.Def[SyncCountrySetsInput, SyncCountrySetsResult]{
	Name:    "network.SyncCountrySets",
	Summary: "Block countries' networks",
	Description: "Puts the networks of the countries given, from the lists network.RefreshCountryData keeps, in the firewall's set of blocked " +
		"countries, replacing what it held. It changes nothing when the set already holds them.",
	Effects: func(in SyncCountrySetsInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFirewall, Action: "block-countries", Target: "countries", Detail: strings.Join(in.Countries, ", ")}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SyncCountrySetsInput) (SyncCountrySetsResult, error) {
		var res SyncCountrySetsResult
		countries := slices.Clone(in.Countries)
		slices.Sort(countries)
		countries = slices.Compact(countries)
		fw := env.System.Firewall
		current := [2][]system.SetElement{}
		for i, ref := range countrySets {
			elems, err := fw.Elements(ctx, ref)
			if errors.Is(err, system.ErrNotFound) {
				// The firewall blocks no country; there is nothing to fill.
				if len(countries) == 0 {
					return res, nil
				}
				return res, fmt.Errorf("the firewall has no set for blocked countries; apply the firewall first")
			}
			if err != nil {
				return res, err
			}
			current[i] = elems
		}
		blocked, err := blockedNetworks(ctx, env.System.Files, countries, env.Check)
		if err != nil {
			return res, err
		}
		res.UpdatedAt, res.Blocked, res.Missing = blocked.UpdatedAt, blocked.Blocked, blocked.Missing
		want4, want6 := blocked.V4, blocked.V6
		h := sha256.New()
		fmt.Fprintf(h, "%s\n%s\n", strings.Join(want4, ","), strings.Join(want6, ","))
		hash := hex.EncodeToString(h.Sum(nil))
		var loaded countryLoaded
		if data, err := env.System.Files.ReadFile(ctx, countryLoadedFile, 4<<10); err == nil {
			_ = json.Unmarshal(data, &loaded)
		}
		emptied := (len(want4) > 0 && len(current[0]) == 0) || (len(want6) > 0 && len(current[1]) == 0)
		if loaded.Hash == hash && !emptied {
			return res, nil
		}
		effect := system.Effect{Type: system.EffectFirewall, Action: "block-countries", Target: "countries", Detail: strings.Join(countries, ", ")}
		if env.Check {
			res.Result = agent.Changed(effect)
			return res, nil
		}
		for i, ref := range countrySets {
			if err := inChunks(current[i], func(chunk []system.SetElement) error { return fw.DeleteElements(ctx, ref, chunk...) }); err != nil {
				return res, err
			}
			want := want4
			if i == 1 {
				want = want6
			}
			elems := make([]system.SetElement, len(want))
			for j, v := range want {
				elems[j] = system.SetElement{Value: v}
			}
			if err := inChunks(elems, func(chunk []system.SetElement) error { return fw.AddElements(ctx, ref, chunk...) }); err != nil {
				return res, err
			}
		}
		data, _ := json.Marshal(countryLoaded{Hash: hash})
		if err := ensureDir(ctx, env.System.Files, countryDir); err != nil {
			return res, err
		}
		if err := env.System.Files.WriteFile(ctx, countryLoadedFile, data, 0o600, system.Owner{}); err != nil {
			return res, err
		}
		res.Result = agent.Changed(effect)
		return res, nil
	},
})

// setChunk is how many elements one call adds or removes.
const setChunk = 5000

func inChunks(elems []system.SetElement, fn func([]system.SetElement) error) error {
	for start := 0; start < len(elems); start += setChunk {
		if err := fn(elems[start:min(start+setChunk, len(elems))]); err != nil {
			return err
		}
	}
	return nil
}

// mergeAll4 merges IPv4 networks of several countries, which touch where
// two countries' allocations meet.
func mergeAll4(list []string) []string {
	var spans []span4
	for _, s := range list {
		if p, err := netip.ParsePrefix(s); err == nil && p.Addr().Is4() {
			first := uint64(v4int(p.Masked().Addr()))
			spans = append(spans, span4{first: first, last: first + (uint64(1) << (32 - p.Bits())) - 1})
		}
	}
	if len(spans) == 0 {
		return nil
	}
	return spanPrefixes(mergeSpans(spans))
}

func mergeAll6(list []string) []string {
	var prefixes []netip.Prefix
	for _, s := range list {
		if p, err := netip.ParsePrefix(s); err == nil && p.Addr().Is6() {
			prefixes = append(prefixes, p.Masked())
		}
	}
	if len(prefixes) == 0 {
		return nil
	}
	return mergePrefixes6(prefixes)
}

// UnbanInput names an address to let in again.
type UnbanAddressInput struct {
	Address string `json:"address" doc:"The banned address or network" example:"203.0.113.66"`
}

// Validate implements agent.Input.
func (in UnbanAddressInput) Validate() error {
	if _, ok := parseAddrOrPrefix(in.Address); !ok {
		return fmt.Errorf("%q isn't an address or network", in.Address)
	}
	return nil
}

// banSetsOf lists the ban sets an address of its family is in.
func banSetsOf(v6 bool) []system.SetRef {
	var out []system.SetRef
	for _, jail := range append(slices.Clone(watchedJails), JailManual) {
		out = append(out, system.FirewallSet("ban_"+jail, v6))
	}
	return out
}

// Unban removes an address from every ban set it is in, whichever watcher
// put it there, with the bans of the networks it is in and of what it
// covers, so an IPv6 address banned with its network gets in again.
var Unban = agent.Register(agent.Def[UnbanAddressInput, agent.Result]{
	Name:    "network.Unban",
	Summary: "Lift a ban",
	Description: "Removes an address or network from every ban set of the firewall it is in, with the banned networks it is in and the " +
		"banned addresses it covers, so it gets in again. An address that isn't banned changes nothing.",
	Effects: func(in UnbanAddressInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFirewall, Action: "unban", Target: in.Address}}
	},
	Run: func(ctx context.Context, env *agent.Env, in UnbanAddressInput) (agent.Result, error) {
		p, _ := parseAddrOrPrefix(in.Address)
		value := p.String()
		if p.IsSingleIP() {
			value = p.Addr().String()
		}
		fw := env.System.Firewall
		found := map[system.SetRef][]system.SetElement{}
		var refs []system.SetRef
		for _, ref := range banSetsOf(p.Addr().Is6()) {
			elems, err := fw.Elements(ctx, ref)
			if errors.Is(err, system.ErrNotFound) {
				continue
			}
			if err != nil {
				return agent.Result{}, err
			}
			for _, e := range elems {
				if elementOverlaps(e.Value, p) {
					found[ref] = append(found[ref], system.SetElement{Value: e.Value})
				}
			}
			if len(found[ref]) > 0 {
				refs = append(refs, ref)
			}
		}
		if len(refs) == 0 {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectFirewall, Action: "unban", Target: value}
		if env.Check {
			return agent.Changed(effect), nil
		}
		for _, ref := range refs {
			if err := fw.DeleteElements(ctx, ref, found[ref]...); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effect), nil
	},
})

// elementOverlaps reports whether an element of a set, an address, a
// network or a range, has an address in common with a network.
func elementOverlaps(v string, p netip.Prefix) bool {
	if q, ok := parseAddrOrPrefix(v); ok {
		return q.Overlaps(p)
	}
	first, last, ok := strings.Cut(v, "-")
	if !ok {
		return false
	}
	a, errA := netip.ParseAddr(first)
	b, errB := netip.ParseAddr(last)
	if errA != nil || errB != nil {
		return false
	}
	lo := p.Masked().Addr()
	hi := lastAddr(p)
	return a.Unmap().Compare(hi) <= 0 && lo.Compare(b.Unmap()) <= 0
}

// lastAddr is the last address of a network.
func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Masked().Addr().AsSlice()
	for i := p.Bits(); i < len(b)*8; i++ {
		b[i/8] |= 0x80 >> (i % 8)
	}
	a, _ := netip.AddrFromSlice(b)
	return a.Unmap()
}

// hostsFile is the file the fully qualified name is set in, as Debian's
// installer does: 127.0.1.1 followed by the full name and the host name.
const hostsFile = "/etc/hosts"

// hostsMarker ends the line Racksail keeps, so it finds it again.
const hostsMarker = "# racksail"

var hostsNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// SetHostsNameInput is the server's names.
type SetHostsNameInput struct {
	Hostname string `json:"hostname" doc:"The host name" example:"server1"`
	FQDN     string `json:"fqdn,omitempty" doc:"The fully qualified name; the host name alone when left out" example:"server1.example.com"`
}

// Validate implements agent.Input.
func (in SetHostsNameInput) Validate() error {
	if !hostsNamePattern.MatchString(in.Hostname) || strings.Contains(in.Hostname, ".") {
		return fmt.Errorf("host name %q", in.Hostname)
	}
	if in.FQDN != "" && (!hostsNamePattern.MatchString(in.FQDN) || len(in.FQDN) > 253 || !strings.HasPrefix(in.FQDN, in.Hostname+".")) {
		return fmt.Errorf("fully qualified name %q must be the host name followed by a domain", in.FQDN)
	}
	return nil
}

// RenderHosts sets the server's names in a hosts file: Racksail's line for
// 127.0.1.1 replaces any other line for that address, and every other line
// stays as it was.
func RenderHosts(current []byte, hostname, fqdn string) []byte {
	names := hostname
	if fqdn != "" && fqdn != hostname {
		names = fqdn + " " + hostname
	}
	line := "127.0.1.1\t" + names + "\t" + hostsMarker
	var out []string
	placed := false
	for _, l := range strings.Split(strings.TrimRight(string(current), "\n"), "\n") {
		fields := strings.Fields(l)
		if len(fields) > 0 && fields[0] == "127.0.1.1" {
			if !placed {
				out = append(out, line)
				placed = true
			}
			continue
		}
		if l == "" && len(out) == 0 {
			continue
		}
		out = append(out, l)
	}
	if !placed {
		// After the localhost lines, as the installer writes it.
		at := 0
		for i, l := range out {
			if f := strings.Fields(l); len(f) > 0 && (f[0] == "127.0.0.1" || f[0] == "::1") {
				at = i + 1
				break
			}
		}
		out = slices.Insert(out, at, line)
	}
	return []byte(strings.Join(out, "\n") + "\n")
}

// SetHostsName keeps the server's names in /etc/hosts, so its fully
// qualified name resolves on the server itself, as mail servers and the
// hostname command expect.
var SetHostsName = agent.Register(agent.Def[SetHostsNameInput, agent.Result]{
	Name:    "network.SetHostsName",
	Summary: "Set the server's names in /etc/hosts",
	Description: "Keeps the line for 127.0.1.1 in /etc/hosts as the fully qualified name followed by the host name, as Debian's installer " +
		"writes it, so the full name resolves on the server. Every other line stays as it is.",
	Effects: func(in SetHostsNameInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: hostsFile}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SetHostsNameInput) (agent.Result, error) {
		files := env.System.Files
		current, err := files.ReadFile(ctx, hostsFile, 1<<20)
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		next := RenderHosts(current, in.Hostname, in.FQDN)
		if bytes.Equal(current, next) {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: hostsFile}
		if env.Check {
			return agent.Changed(effect), nil
		}
		return agent.Changed(effect), files.WriteFile(ctx, hostsFile, next, 0o644, system.Owner{})
	},
})

// CountriesOfInput lists addresses to find the countries of.
type CountriesOfInput struct {
	Addresses []netip.Addr `json:"addresses" doc:"The addresses" example:"[\"198.51.100.7\"]"`
}

// Validate implements agent.Input.
func (in CountriesOfInput) Validate() error {
	if len(in.Addresses) == 0 || len(in.Addresses) > 16 {
		return fmt.Errorf("give between 1 and 16 addresses")
	}
	for _, a := range in.Addresses {
		if !a.IsValid() {
			return fmt.Errorf("give addresses")
		}
	}
	return nil
}

// AddressCountry is the country an address is in.
type AddressCountry struct {
	Address netip.Addr `json:"address" doc:"The address"`
	Country string     `json:"country,omitempty" doc:"The country whose networks it is in, by ISO 3166 code; empty when the lists have it in none"`
}

// CountriesOfResult is the countries of some addresses.
type CountriesOfResult struct {
	// Known is false before the registries' lists were first downloaded,
	// when no address is in any country.
	Known     bool             `json:"known" doc:"Whether the countries' address lists were downloaded"`
	UpdatedAt string           `json:"updatedAt,omitempty" doc:"When they were"`
	Countries []AddressCountry `json:"countries,omitempty" doc:"Each address with its country"`
}

// CountriesOf finds which countries addresses are in, by the lists
// RefreshCountryData keeps, as blocking those countries would.
var CountriesOf = agent.Register(agent.Def[CountriesOfInput, CountriesOfResult]{
	Name:    "network.CountriesOf",
	Summary: "Find the countries of addresses",
	Description: "Answers with the country whose networks each address is in, by the regional internet registries' lists " +
		"network.RefreshCountryData keeps, as blocking that country would drop it. Before the lists were first downloaded, known is false.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in CountriesOfInput) (CountriesOfResult, error) {
		cache, err := readCountryCache(ctx, env.System.Files)
		if err != nil {
			return CountriesOfResult{}, err
		}
		res := CountriesOfResult{Known: len(cache.Registries) > 0, UpdatedAt: cache.UpdatedAt}
		for _, a := range in.Addresses {
			res.Countries = append(res.Countries, AddressCountry{Address: a.Unmap(), Country: cache.CountryOf(a)})
		}
		return res, nil
	},
})

// BanNetworkInput bans an address or a network in one of the ban sets.
type BanNetworkInput struct {
	Set     system.SetRef `json:"set" doc:"The ban set, one of the firewall's ban_ sets"`
	Address string        `json:"address" doc:"The address or network to ban" example:"203.0.113.66"`
	Timeout time.Duration `json:"timeout" doc:"How long the ban lasts"`
}

// Validate implements agent.Input.
func (in BanNetworkInput) Validate() error {
	p, ok := parseAddrOrPrefix(in.Address)
	switch {
	case !in.Set.Valid() || in.Set.Family != "inet" || in.Set.Table != system.FirewallTable || !strings.HasPrefix(in.Set.Set, "ban_"):
		return fmt.Errorf("%s isn't one of the firewall's ban sets", in.Set.Set)
	case !ok:
		return fmt.Errorf("%q isn't an address or network", in.Address)
	case strings.HasSuffix(in.Set.Set, "_v6") != p.Addr().Is6():
		return fmt.Errorf("%s isn't of the family of %s", in.Address, in.Set.Set)
	case in.Timeout < time.Second:
		return fmt.Errorf("ban %s for a second or more", in.Address)
	}
	return nil
}

// BanNetwork bans an address or a network for a while. Ban sets hold
// networks, which can't overlap there: a network takes the place of what
// it covers, and a ban of a network the address is in already is made to
// last as long as asked instead.
var BanNetwork = agent.Register(agent.Def[BanNetworkInput, agent.Result]{
	Name:    "network.BanNetwork",
	Summary: "Ban an address or a network",
	Description: "Adds an address or a network to one of the firewall's ban sets for a while, in place of the banned addresses and " +
		"networks it covers. When a network it is in is banned already, that ban is made to last as long as asked, unless it lasts " +
		"longer already, and nothing else changes.",
	Effects: func(in BanNetworkInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFirewall, Action: "ban", Target: in.Address, Detail: in.Set.Set}}
	},
	Run: func(ctx context.Context, env *agent.Env, in BanNetworkInput) (agent.Result, error) {
		fw := env.System.Firewall
		p, _ := parseAddrOrPrefix(in.Address)
		elems, err := fw.Elements(ctx, in.Set)
		if err != nil {
			return agent.Result{}, err
		}
		add := system.SetElement{Value: banValue(p), Timeout: in.Timeout.Truncate(time.Second)}
		var replaced []system.SetElement
		for _, e := range elems {
			q, ok := parseAddrOrPrefix(e.Value)
			if !ok || !q.Overlaps(p) {
				continue
			}
			if q.Bits() <= p.Bits() {
				// Banned already, as part of q.
				if e.Timeout == 0 || e.Timeout >= add.Timeout {
					return agent.Unchanged(), nil
				}
				add.Value = e.Value
			}
			replaced = append(replaced, e)
		}
		var effects []system.Effect
		for _, e := range replaced {
			effects = append(effects, system.Effect{Type: system.EffectFirewall, Action: "unban", Target: e.Value, Detail: in.Set.Set})
		}
		effects = append(effects, system.Effect{Type: system.EffectFirewall, Action: "ban", Target: add.Value, Detail: in.Set.Set})
		if env.Check {
			return agent.Changed(effects...), nil
		}
		if len(replaced) > 0 {
			gone := make([]system.SetElement, 0, len(replaced))
			for _, e := range replaced {
				gone = append(gone, system.SetElement{Value: e.Value})
			}
			if err := fw.DeleteElements(ctx, in.Set, gone...); err != nil {
				return agent.Result{}, err
			}
		}
		if err := fw.AddElements(ctx, in.Set, add); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effects...), nil
	},
})

// banValue is how a ban set holds a network: an address alone when it is
// one.
func banValue(p netip.Prefix) string {
	if p.IsSingleIP() {
		return p.Addr().String()
	}
	return p.Masked().String()
}
