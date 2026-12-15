package installer

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
	"github.com/vilanobeachflorida/racksail/packaging/motd"
)

// imageMemory is the memory the USB image's kernel settings are made for
// until the start knows the server's.
const imageMemory = 4 << 30

// StickLayer is what makes Debian's system with a NAS's software one that
// runs Racksail from a USB stick: the files an install writes to a server's
// system disk, and the units only a stick has. links are the units' links,
// by path, that systemctl enable would make.
//
// It has nothing that belongs to one server, so every stick has the same.
func StickLayer() (files []agent.TargetFile, links map[string]string, err error) {
	users, dirs, err := sysusersAndTmpfiles()
	if err != nil {
		return nil, nil, err
	}
	tuning, err := tuningFiles(imageMemory)
	if err != nil {
		return nil, nil, err
	}
	files = append([]agent.TargetFile{
		{Path: system.ConfigFile, Content: settingsFile(&Answers{}), Mode: 0o644},
		{Path: "/usr/lib/sysusers.d/racksail.conf", Content: users, Mode: 0o644},
		{Path: "/usr/lib/tmpfiles.d/racksail.conf", Content: dirs, Mode: 0o644},
		{Path: motd.Path, Content: motd.Script, Mode: 0o755},
		{Path: motd.ConsoleDropInPath, Content: motd.ConsoleDropIn(InstalledBinary), Mode: 0o644},
	}, tuning...)

	units, err := Units(InstalledBinary)
	if err != nil {
		return nil, nil, err
	}
	own, err := usb.Units(InstalledBinary)
	if err != nil {
		return nil, nil, err
	}
	maps.Copy(units, own)
	// The agent installs this one with a server's first firewall rules. It
	// does nothing without them, and with them it has to be there before
	// the network is.
	units[system.FirewallBootUnitName] = system.FirewallBootUnit()
	for _, name := range slices.Sorted(maps.Keys(units)) {
		files = append(files, agent.TargetFile{Path: path.Join(system.UnitDir, name), Content: units[name], Mode: 0o644})
	}
	other := usb.OtherFiles()
	for _, p := range slices.Sorted(maps.Keys(other)) {
		files = append(files, agent.TargetFile{Path: p, Content: other[p], Mode: 0o644})
	}

	links = map[string]string{"/etc/resolv.conf": "/run/systemd/resolve/stub-resolv.conf"}
	enable := append([]string{system.FirewallBootUnitName}, usb.EnabledUnits()...)
	for _, name := range enabledUnits {
		if _, ok := units[name]; ok {
			enable = append(enable, name)
		}
	}
	for _, name := range enable {
		targets := wantedBy(units[name])
		if len(targets) == 0 {
			return nil, nil, fmt.Errorf("nothing starts %s", name)
		}
		for _, t := range targets {
			links[path.Join(system.UnitDir, t+".wants", name)] = path.Join(system.UnitDir, name)
		}
	}
	return files, links, nil
}

// wantedBy lists the units a unit starts with once it is enabled.
func wantedBy(unit []byte) []string {
	var out []string
	for line := range strings.Lines(string(unit)) {
		if targets, ok := strings.CutPrefix(strings.TrimSpace(line), "WantedBy="); ok {
			out = append(out, strings.Fields(targets)...)
		}
	}
	return out
}
