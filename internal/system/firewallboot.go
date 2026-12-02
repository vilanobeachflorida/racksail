package system

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The firewall's rules live in the kernel, so they are gone after a
// reboot until something loads them again. The agent keeps a copy of what
// it last applied, with the addresses its sets held, and a unit loads it
// early at boot, before any network interface comes up.
const (
	// FirewallBootUnitName is the unit that loads the saved firewall at
	// boot.
	FirewallBootUnitName = "racksail-firewall.service"
	// FirewallBootFile is what it loads. Only root reads it.
	FirewallBootFile = AgentStateDir + "/firewall-boot.nft"
	// nftProgram is nftables' command-line tool on Debian.
	nftProgram = "/usr/sbin/nft"
)

// firewallBootChunk is how many elements one add element statement of the
// boot file carries, so a big country list doesn't make one huge line.
const firewallBootChunk = 1000

// FirewallBootUnit renders the unit that loads the saved firewall at boot.
// It runs before network-pre.target, so the server never takes traffic
// without its rules, and does nothing until the agent has saved them.
func FirewallBootUnit() []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s\n", GeneratedHeader)
	b.WriteString("[Unit]\n")
	b.WriteString("Description=Racksail firewall\n")
	b.WriteString("Documentation=https://vilanobeachflorida.github.io/racksail/modules/network/\n")
	b.WriteString("DefaultDependencies=no\n")
	b.WriteString("Wants=network-pre.target\n")
	b.WriteString("Before=network-pre.target shutdown.target\n")
	b.WriteString("Conflicts=shutdown.target\n")
	fmt.Fprintf(&b, "RequiresMountsFor=%s\n", AgentStateDir)
	fmt.Fprintf(&b, "ConditionPathExists=%s\n", FirewallBootFile)
	b.WriteString("\n[Service]\n")
	b.WriteString("Type=oneshot\n")
	b.WriteString("RemainAfterExit=yes\n")
	fmt.Fprintf(&b, "ExecStart=%s --file %s\n", nftProgram, FirewallBootFile)
	b.WriteString("ProtectSystem=strict\n")
	b.WriteString("ProtectHome=yes\n")
	b.WriteString("PrivateTmp=yes\n")
	b.WriteString("NoNewPrivileges=yes\n")
	b.WriteString("CapabilityBoundingSet=CAP_NET_ADMIN\n")
	b.WriteString("\n[Install]\n")
	b.WriteString("WantedBy=sysinit.target\n")
	return b.Bytes()
}

// FirewallBootScript renders what the boot unit loads: every table of the
// ruleset, replacing a table of the same name if one is there, followed by
// the addresses the sets held when it was saved, those that expire with the
// time they had left.
func FirewallBootScript(ruleset []byte, elements map[SetRef][]SetElement) ([]byte, error) {
	tables, err := CheckRuleset(ruleset)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s\n", GeneratedHeader)
	for _, t := range tables {
		// Declaring the table first makes deleting it work whether or not
		// it exists, so loading the file twice gives the same result.
		fmt.Fprintf(&b, "table %s %s\ndelete table %s %s\n", t.Family, t.Name, t.Family, t.Name)
	}
	b.Write(bytes.TrimPrefix(ruleset, []byte(GeneratedHeader+"\n")))
	if !bytes.HasSuffix(ruleset, []byte("\n")) {
		b.WriteByte('\n')
	}
	refs := make([]SetRef, 0, len(elements))
	for ref := range elements {
		refs = append(refs, ref)
	}
	slices.SortFunc(refs, func(x, y SetRef) int {
		return strings.Compare(x.Family+" "+x.Table+" "+x.Set, y.Family+" "+y.Table+" "+y.Set)
	})
	for _, ref := range refs {
		if !ref.Valid() || !declares(tables, ref) {
			return nil, fmt.Errorf("set %s %s %s isn't one the ruleset declares: %w", ref.Family, ref.Table, ref.Set, ErrInvalid)
		}
		elems := slices.Clone(elements[ref])
		slices.SortFunc(elems, func(x, y SetElement) int { return strings.Compare(x.Value, y.Value) })
		for start := 0; start < len(elems); start += firewallBootChunk {
			end := min(start+firewallBootChunk, len(elems))
			parts := make([]string, 0, end-start)
			for _, e := range elems[start:end] {
				part, err := bootElement(e)
				if err != nil {
					return nil, err
				}
				parts = append(parts, part)
			}
			fmt.Fprintf(&b, "add element %s %s %s { %s }\n", ref.Family, ref.Table, ref.Set, strings.Join(parts, ", "))
		}
	}
	return b.Bytes(), nil
}

func declares(tables []RulesetTable, ref SetRef) bool {
	for _, t := range tables {
		if t.Family == ref.Family && t.Name == ref.Table && slices.Contains(t.Sets, ref.Set) {
			return true
		}
	}
	return false
}

func bootElement(e SetElement) (string, error) {
	if !ValidSetElement(e.Value) && !ValidPortElement(e.Value) {
		return "", fmt.Errorf("set element %q: %w", e.Value, ErrInvalid)
	}
	if e.Timeout <= 0 {
		return e.Value, nil
	}
	secs := int64(e.Timeout.Round(time.Second) / time.Second)
	if secs < 1 {
		secs = 1
	}
	return e.Value + " timeout " + strconv.FormatInt(secs, 10) + "s", nil
}
