package linux

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

type firewall struct{ h *host }

// racksailTables lists the tables Racksail owns in the running ruleset.
func (f *firewall) racksailTables(ctx context.Context) ([]system.RulesetTable, error) {
	out, err := f.h.exec(ctx, progNft, "--json", "list", "tables")
	if err != nil {
		return nil, fmt.Errorf("listing nftables tables: %w", err)
	}
	return parseNftTables(out)
}

func parseNftTables(out []byte) ([]system.RulesetTable, error) {
	var doc struct {
		Nftables []struct {
			Table *struct {
				Family string `json:"family"`
				Name   string `json:"name"`
			} `json:"table"`
		} `json:"nftables"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, fmt.Errorf("reading nft output: %w", err)
	}
	var tables []system.RulesetTable
	for _, item := range doc.Nftables {
		if item.Table != nil && strings.HasPrefix(item.Table.Name, "racksail") {
			tables = append(tables, system.RulesetTable{Family: item.Table.Family, Name: item.Table.Name})
		}
	}
	return tables, nil
}

// script builds one nft transaction that deletes Racksail's current tables
// and creates the new ones, so the switch is atomic. Addresses in sets with
// timeouts, such as bans, survive the switch with the time they had left
// when the new ruleset declares the same sets, and so do blocked countries'
// networks and accounts' cgroups, in the same transaction. cgroups says
// whether it carries cgroups over, which may go before nft loads it.
func (f *firewall) script(ctx context.Context, ruleset []byte) (script []byte, cgroups bool, err error) {
	tables, err := system.CheckRuleset(ruleset)
	if err != nil {
		return nil, false, err
	}
	current, err := f.racksailTables(ctx)
	if err != nil {
		return nil, false, err
	}
	kept, err := f.keptElements(ctx, tables)
	if err != nil {
		return nil, false, err
	}
	for _, k := range kept {
		cgroups = cgroups || k.cgroups
	}
	return buildNftScript(current, ruleset, kept), cgroups, nil
}

// keptSet is a set whose elements are carried over to a new ruleset.
type keptSet struct {
	ref system.SetRef
	// cgroups says the set holds cgroups, by their paths.
	cgroups bool
	elems   []system.SetElement
}

// cgroupRoot is where the cgroup tree is mounted, which cgroup sets'
// paths are relative to.
const cgroupRoot = "/sys/fs/cgroup"

func (f *firewall) keptElements(ctx context.Context, newTables []system.RulesetTable) ([]keptSet, error) {
	out, err := f.h.exec(ctx, progNft, "--json", "list", "sets")
	if err != nil {
		return nil, fmt.Errorf("listing nftables sets: %w", err)
	}
	var kept []keptSet
	for _, k := range parseKeptSets(out) {
		if !rulesetDeclaresSet(newTables, k.ref) {
			continue
		}
		elems, err := f.Elements(ctx, k.ref)
		if err != nil {
			return nil, err
		}
		if k.cgroups {
			// nft refuses a cgroup that is gone, as one whose service
			// stopped, and with it the whole switch; systemd puts the
			// service back when it starts again.
			elems = slices.DeleteFunc(elems, func(e system.SetElement) bool { return !f.cgroupExists(e.Value) })
		}
		if len(elems) > 0 {
			k.elems = elems
			kept = append(kept, k)
		}
	}
	return kept, nil
}

// cgroupExists reports whether a cgroup, by its path below the cgroup
// root, is there.
func (f *firewall) cgroupExists(p string) bool {
	if !system.ValidCgroupPath(p) {
		return false
	}
	info, err := os.Stat(f.h.path(path.Join(cgroupRoot, path.Clean("/"+p))))
	return err == nil && info.IsDir()
}

// parseKeptSets returns Racksail's sets whose elements are added outside
// the ruleset, which a new ruleset would otherwise empty until they are
// added again: those with the timeout flag, such as bans, the block sets
// blocked countries fill, the cluster sets the cluster module fills with
// its servers and the ports they reach, and the cgroup sets systemd puts
// accounts' services in. The ruleset declares none of them with elements
// of its own.
func parseKeptSets(out []byte) []keptSet {
	var doc struct {
		Nftables []struct {
			Set *struct {
				Family string   `json:"family"`
				Name   string   `json:"name"`
				Table  string   `json:"table"`
				Type   any      `json:"type"`
				Flags  []string `json:"flags"`
			} `json:"set"`
		} `json:"nftables"`
	}
	if json.Unmarshal(out, &doc) != nil {
		return nil
	}
	var sets []keptSet
	for _, item := range doc.Nftables {
		s := item.Set
		if s == nil || !strings.HasPrefix(s.Table, "racksail") {
			continue
		}
		// Dynamic sets are rate-limit meters; starting them over is fine.
		dynamic, timeout := slices.Contains(s.Flags, "dynamic"), slices.Contains(s.Flags, "timeout")
		cgroups := s.Type == "cgroupsv2"
		if (timeout && !dynamic) || strings.HasPrefix(s.Name, "block_") || strings.HasPrefix(s.Name, "cluster_") || cgroups {
			sets = append(sets, keptSet{ref: system.SetRef{Family: s.Family, Table: s.Table, Set: s.Name}, cgroups: cgroups})
		}
	}
	return sets
}

// rulesetDeclaresSet reports whether the new ruleset declares the set in
// the same table.
func rulesetDeclaresSet(tables []system.RulesetTable, ref system.SetRef) bool {
	for _, t := range tables {
		if t.Family == ref.Family && t.Name == ref.Table && slices.Contains(t.Sets, ref.Set) {
			return true
		}
	}
	return false
}

// buildNftScript writes the transaction. An element of a kept set that
// can't be written, which nft wouldn't have listed, is left out on its own,
// so the rest of its set is still carried over.
func buildNftScript(current []system.RulesetTable, ruleset []byte, kept []keptSet) []byte {
	var b bytes.Buffer
	for _, t := range current {
		fmt.Fprintf(&b, "delete table %s %s\n", t.Family, t.Name)
	}
	b.Write(ruleset)
	if !bytes.HasSuffix(ruleset, []byte("\n")) {
		b.WriteByte('\n')
	}
	for _, k := range kept {
		parts := make([]string, 0, len(k.elems))
		for _, e := range k.elems {
			if part, err := elementPart(e, true); err == nil {
				parts = append(parts, part)
			}
		}
		if len(parts) > 0 {
			fmt.Fprintf(&b, "add element %s %s %s { %s }\n", k.ref.Family, k.ref.Table, k.ref.Set, strings.Join(parts, ", "))
		}
	}
	return b.Bytes()
}

func (f *firewall) Check(ctx context.Context, ruleset []byte) error {
	script, _, err := f.script(ctx, ruleset)
	if err != nil {
		return err
	}
	_, err = f.h.execInput(ctx, script, progNft, "--check", "--file", "-")
	return wrap("checking the ruleset", err)
}

// Apply loads the ruleset in one transaction. A cgroup it carries over can
// go between reading the sets and nft loading the script, as when its
// service stops just then, which fails the transaction and changes nothing,
// so a failure with cgroups kept is tried once more from what is there now.
func (f *firewall) Apply(ctx context.Context, ruleset []byte) error {
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		var script []byte
		var cgroups bool
		if script, cgroups, err = f.script(ctx, ruleset); err != nil {
			return err
		}
		if _, err = f.h.execInput(ctx, script, progNft, "--file", "-"); err == nil || !cgroups {
			break
		}
	}
	return wrap("applying the ruleset", err)
}

func (f *firewall) Ruleset(ctx context.Context) ([]byte, error) {
	tables, err := f.racksailTables(ctx)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	for _, t := range tables {
		out, err := f.h.exec(ctx, progNft, "list", "table", t.Family, t.Name)
		if err != nil {
			return nil, fmt.Errorf("listing table %s %s: %w", t.Family, t.Name, err)
		}
		b.Write(out)
	}
	return b.Bytes(), nil
}

func elementList(elems []system.SetElement, withTimeout bool) (string, error) {
	parts := make([]string, 0, len(elems))
	for _, e := range elems {
		part, err := elementPart(e, withTimeout)
		if err != nil {
			return "", err
		}
		parts = append(parts, part)
	}
	return "{ " + strings.Join(parts, ", ") + " }", nil
}

// elementPart writes one element of a set, with its timeout when asked.
func elementPart(e system.SetElement, withTimeout bool) (string, error) {
	part := e.Value
	switch {
	case system.ValidSetElement(e.Value), system.ValidPortElement(e.Value):
	case system.ValidCgroupPath(e.Value):
		// A set of cgroups takes them by their path, which nft reads as a
		// string.
		part = `"` + e.Value + `"`
	default:
		return "", fmt.Errorf("set element %q: %w", e.Value, system.ErrInvalid)
	}
	if withTimeout && e.Timeout > 0 {
		part += " timeout " + strconv.FormatInt(int64(e.Timeout/time.Second), 10) + "s"
	}
	return part, nil
}

func (f *firewall) elements(ctx context.Context, verb string, set system.SetRef, elems []system.SetElement) error {
	if !set.Valid() {
		return fmt.Errorf("set %s %s %s: %w", set.Family, set.Table, set.Set, system.ErrInvalid)
	}
	if len(elems) == 0 {
		return nil
	}
	list, err := elementList(elems, verb == "add")
	if err != nil {
		return err
	}
	_, err = f.h.exec(ctx, progNft, verb, "element", set.Family, set.Table, set.Set, list)
	return wrap(verb+" elements of set "+set.Set, err)
}

func (f *firewall) AddElements(ctx context.Context, set system.SetRef, elems ...system.SetElement) error {
	return f.elements(ctx, "add", set, elems)
}

func (f *firewall) DeleteElements(ctx context.Context, set system.SetRef, elems ...system.SetElement) error {
	return f.elements(ctx, "delete", set, elems)
}

func (f *firewall) Elements(ctx context.Context, set system.SetRef) ([]system.SetElement, error) {
	if !set.Valid() {
		return nil, fmt.Errorf("set %s %s %s: %w", set.Family, set.Table, set.Set, system.ErrInvalid)
	}
	out, err := f.h.exec(ctx, progNft, "--json", "list", "set", set.Family, set.Table, set.Set)
	if err != nil {
		return nil, fmt.Errorf("listing set %s: %w", set.Set, err)
	}
	return parseNftSet(out)
}

// parseNftSet reads the elements of a set from nft's JSON output. Elements
// are plain addresses, prefixes, networks and ports, or objects carrying a
// timeout.
func parseNftSet(out []byte) ([]system.SetElement, error) {
	var doc struct {
		Nftables []struct {
			Set *struct {
				Elem []json.RawMessage `json:"elem"`
			} `json:"set"`
		} `json:"nftables"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, fmt.Errorf("reading nft output: %w", err)
	}
	var elems []system.SetElement
	for _, item := range doc.Nftables {
		if item.Set == nil {
			continue
		}
		for _, raw := range item.Set.Elem {
			e, ok := parseNftElement(raw)
			if ok {
				elems = append(elems, e)
			}
		}
	}
	sort.Slice(elems, func(i, j int) bool { return elems[i].Value < elems[j].Value })
	return elems, nil
}

func parseNftElement(raw json.RawMessage) (system.SetElement, bool) {
	var plain string
	if json.Unmarshal(raw, &plain) == nil {
		return system.SetElement{Value: plain}, true
	}
	var obj struct {
		Prefix *struct {
			Addr string `json:"addr"`
			Len  int    `json:"len"`
		} `json:"prefix"`
		Elem *struct {
			Val     json.RawMessage `json:"val"`
			Expires int64           `json:"expires"`
		} `json:"elem"`
		// Range is what a set that merges intervals lists for addresses
		// that aren't one network.
		Range []string `json:"range"`
		// Concat is an element of a set of networks and ports: the
		// network, then the port.
		Concat []json.RawMessage `json:"concat"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return system.SetElement{}, false
	}
	switch {
	case obj.Prefix != nil:
		return system.SetElement{Value: obj.Prefix.Addr + "/" + strconv.Itoa(obj.Prefix.Len)}, true
	case len(obj.Range) == 2:
		v := obj.Range[0] + "-" + obj.Range[1]
		return system.SetElement{Value: v}, system.ValidSetElement(v)
	case obj.Elem != nil:
		e, ok := parseNftElement(obj.Elem.Val)
		if ok && obj.Elem.Expires > 0 {
			e.Timeout = time.Duration(obj.Elem.Expires) * time.Second
		}
		return e, ok
	case len(obj.Concat) == 2:
		network, ok := parseNftElement(obj.Concat[0])
		if from, to, isRange := strings.Cut(network.Value, "-"); isRange {
			// An interval set may list one address, or a network, as the
			// range of addresses it spans.
			network.Value = rangeNetwork(from, to)
		}
		port, portOK := nftPort(obj.Concat[1])
		v := network.Value + " . " + port
		return system.SetElement{Value: v}, ok && portOK && system.ValidPortElement(v)
	}
	return system.SetElement{}, false
}

// rangeNetwork writes a range of addresses as the cluster module writes
// what it adds: one address, or the network the range spans exactly; the
// range itself otherwise.
func rangeNetwork(from, to string) string {
	if from == to {
		return from
	}
	a, errA := netip.ParseAddr(from)
	b, errB := netip.ParseAddr(to)
	if errA != nil || errB != nil || a.Is4() != b.Is4() {
		return from + "-" + to
	}
	for bits := 0; bits < a.BitLen(); bits++ {
		if p := netip.PrefixFrom(a, bits); p.Masked().Addr() == a && lastAddress(p) == b {
			return p.String()
		}
	}
	return from + "-" + to
}

// lastAddress is the last address of a network.
func lastAddress(p netip.Prefix) netip.Addr {
	raw := p.Masked().Addr().AsSlice()
	for i := p.Bits(); i < len(raw)*8; i++ {
		raw[i/8] |= 0x80 >> (i % 8)
	}
	a, _ := netip.AddrFromSlice(raw)
	return a
}

// nftPort reads the port of an element of a set of networks and ports: a
// number, or a range of one port or more, as an interval set lists them.
func nftPort(raw json.RawMessage) (string, bool) {
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return strconv.Itoa(n), true
	}
	var r struct {
		Range []int `json:"range"`
	}
	if json.Unmarshal(raw, &r) != nil || len(r.Range) != 2 || r.Range[0] > r.Range[1] {
		return "", false
	}
	if r.Range[0] == r.Range[1] {
		return strconv.Itoa(r.Range[0]), true
	}
	return strconv.Itoa(r.Range[0]) + "-" + strconv.Itoa(r.Range[1]), true
}
