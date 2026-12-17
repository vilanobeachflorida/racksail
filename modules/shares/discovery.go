package shares

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Computers find the server and its shares without anyone typing its
// address: Avahi announces it to Macs over Bonjour (mDNS), with its SMB
// service and the shares Time Machine backs up to, and wsdd announces it
// to Windows with WS-Discovery, so it shows up under Network in File
// Explorer. Both are on while any share is reached over SMB, unless the
// module's settings turn them off, and the firewall lets their queries in
// from the networks SMB is let in from.
const (
	avahiUnit       = "avahi-daemon.service"
	avahiSocketUnit = "avahi-daemon.socket"
	// avahiServices is where Avahi reads the services it announces, and
	// avahiServiceFile the module's, which no other operation writes.
	avahiServices    = "/etc/avahi/services"
	avahiServiceFile = avahiServices + "/racksail-shares.service"
	// avahiClaim notes that Racksail installed Avahi for the shares, so the
	// module may stop it once it announces nothing. An Avahi that was there
	// before has none and keeps running, as does one an admin removes the
	// note of.
	avahiClaim = "/etc/avahi/racksail-shares"
	// wsddUnit runs wsdd sandboxed as wsddUser, with the workgroup in the
	// settings. debianWSDDUnit is the one Debian's own package of wsdd
	// starts, which Debian 13 has no package of but a server upgraded from
	// Debian 12 may still run: the module keeps it stopped, since both
	// answer on the same ports.
	wsddUnit       = "racksail-wsdd.service"
	wsddUser       = "racksail-wsdd"
	debianWSDDUnit = "wsdd.service"
	// pythonBinary runs wsdd. It is Debian's Python, from pythonPackage.
	pythonBinary  = "/usr/bin/python3"
	pythonPackage = "python3"
)

// wsddRelease is the wsdd release Racksail installs: one Python file, as it
// is in the project's repository at the commit its release is tagged at,
// since the project attaches no files to its releases. It is checked
// against the SHA-256 pinned here, so nothing fetched beside it decides
// what is trusted. Debian 13 has no package of wsdd; its wsdd2 is another
// program, in C, which anyone on the network can crash.
var wsddRelease = modules.Release{
	Version: "0.9",
	Files: map[string]modules.Download{
		modules.AnyArch: {URL: "https://raw.githubusercontent.com/christgau/wsdd/e9325b5ce312423f9b83f7175949694097a161b2/src/wsdd.py", SHA256: "54e4a5503c029e3fbbfb774291b1e66b1cef695aa6adba9e95fe762a7bda5d0a", Size: 79173},
	},
}

// wsddSource is the release's one file.
var wsddSource = wsddRelease.Files[modules.AnyArch]

// Downloads are wsdd's one file.
func Downloads() []modules.Download { return wsddRelease.Downloads() }

// wsddFile is the release's file, and wsddDownload how long fetching it may
// take: it is small, and a share waits for it.
const (
	wsddFile     = "wsdd.py"
	wsddDownload = time.Minute
)

// wsddScript is where the release's file is.
func wsddScript() string {
	return modules.RuntimeDir(upstreamWSDD, wsddRelease.Version) + "/" + wsddFile
}

func init() {
	// Only InstallWSDD puts anything where wsdd runs from.
	agent.Guard(modules.RuntimeDir(upstreamWSDD, ""))
}

// The ports announcing takes: mDNS queries, WS-Discovery's probes and the
// HTTP its metadata is fetched over, whose number wsdd also sends its
// announcements from, over UDP.
const (
	mdnsPort    = 5353
	wsdPort     = 3702
	wsdHTTPPort = 5357
)

// Upstream software that announces the shares, by its id in the manifest.
const (
	upstreamAvahi = "avahi-daemon"
	upstreamWSDD  = "wsdd"
)

// announcerUnits are the services the module runs to announce the
// server, for the services view, health checks and metrics.
var announcerUnits = []string{avahiUnit, wsddUnit}

// deviceModel is the model Macs draw the server as, a rack server, both
// from Bonjour before they connect and from Samba after.
const deviceModel = "RackMac"

// maxTimeMachine bounds the Time Machine shares one announcement lists.
const maxTimeMachine = 100

// bonjourShares are the shares Macs may back up to with Time Machine, by
// name, which the announcement lists as backup disks. Hidden shares stay
// out of it, as they do of the list computers browse, and so do those of
// accounts held back, which nobody reaches.
func (w world) bonjourShares() []string {
	var out []string
	for _, s := range w.Shares {
		spec := s.Spec
		if spec.Protocols.SMB && spec.TimeMachine.Enabled && !spec.Hidden && s.Path != "" && !w.held(s.Scope) {
			out = append(out, spec.Name)
		}
	}
	slices.SortFunc(out, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return slices.CompactFunc(out, strings.EqualFold)
}

// avahiService is one service of Avahi's service file.
type avahiService struct {
	Type string   `xml:"type"`
	Port int      `xml:"port"`
	TXT  []string `xml:"txt-record,omitempty"`
}

// avahiName is the service group's name; %h is the server's host name.
type avahiName struct {
	Wildcards string `xml:"replace-wildcards,attr"`
	Value     string `xml:",chardata"`
}

type avahiGroup struct {
	XMLName  xml.Name       `xml:"service-group"`
	Name     avahiName      `xml:"name"`
	Services []avahiService `xml:"service"`
}

// renderBonjour renders the service file Avahi announces the server with:
// its SMB service, the model Macs draw it as, and, when shares are for
// Time Machine, the backup disks Time Machine lists without connecting
// first.
func renderBonjour(timeMachine []string) []byte {
	g := avahiGroup{
		Name: avahiName{Wildcards: "yes", Value: "%h"},
		Services: []avahiService{
			{Type: "_smb._tcp", Port: 445},
			{Type: "_device-info._tcp", Port: 0, TXT: []string{"model=" + deviceModel}},
		},
	}
	if len(timeMachine) > 0 {
		// adVF 0x82 marks a share Time Machine backs up to over SMB, and
		// the system flags of 0x100 say the server speaks SMB.
		disks := avahiService{Type: "_adisk._tcp", Port: 9, TXT: []string{"sys=waMa=0,adVF=0x100"}}
		for i, name := range timeMachine {
			disks.TXT = append(disks.TXT, fmt.Sprintf("dk%d=adVN=%s,adVF=0x82", i, name))
		}
		g.Services = append(g.Services, disks)
	}
	body, err := xml.MarshalIndent(g, "", "  ")
	if err != nil {
		// The types above always marshal.
		panic(err)
	}
	var b bytes.Buffer
	b.WriteString("<?xml version=\"1.0\" standalone='no'?>\n")
	b.WriteString("<!DOCTYPE service-group SYSTEM \"avahi-service.dtd\">\n")
	b.WriteString("<!-- Written by Racksail from the shares module's settings. Changes made here are replaced. -->\n")
	b.Write(body)
	b.WriteString("\n")
	return b.Bytes()
}

// BonjourInput is what Avahi announces of the shares.
type BonjourInput struct {
	// TimeMachine are the shares Macs back up to, by name.
	TimeMachine []string `json:"timeMachine,omitempty" maxItems:"100" doc:"The shares Macs back up to with Time Machine, which are announced as backup disks"`
}

// Validate implements agent.Input.
func (in BonjourInput) Validate() error {
	if len(in.TimeMachine) > maxTimeMachine {
		return fmt.Errorf("announce at most %d Time Machine shares: %w", maxTimeMachine, system.ErrInvalid)
	}
	for i, name := range in.TimeMachine {
		if !shareNamePattern.MatchString(name) {
			return fmt.Errorf("%q isn't a share's name: %w", name, system.ErrInvalid)
		}
		if slices.ContainsFunc(in.TimeMachine[:i], func(n string) bool { return strings.EqualFold(n, name) }) {
			return fmt.Errorf("%s is listed twice: %w", name, system.ErrInvalid)
		}
	}
	return nil
}

// ApplyBonjour writes the service file Avahi announces the server with,
// rendered here from the shares' names, and has Avahi read it again when
// it runs and the file changed.
var ApplyBonjour = agent.Register(agent.Def[BonjourInput, agent.Result]{
	Name:    "shares.ApplyBonjour",
	Summary: "Announce the shares to Macs",
	Description: "Writes the service Avahi announces over Bonjour: the server's SMB service, the model Macs draw it as and the " +
		"shares Time Machine backs up to, and has Avahi read it again when it runs. Nothing happens when the file already says the same.",
	Effects: func(in BonjourInput) []system.Effect {
		return []system.Effect{
			{Type: system.EffectFile, Action: "write", Target: avahiServiceFile},
			{Type: system.EffectService, Action: "reload", Target: avahiUnit},
		}
	},
	Run: func(ctx context.Context, env *agent.Env, in BonjourInput) (agent.Result, error) {
		content := renderBonjour(in.TimeMachine)
		files := env.System.Files
		same, err := sameContent(ctx, files, avahiServiceFile, content)
		if err != nil || same {
			return agent.Unchanged(), err
		}
		effects := []system.Effect{{Type: system.EffectFile, Action: "write", Target: avahiServiceFile}}
		running, err := unitActive(ctx, env, avahiUnit)
		if err != nil {
			return agent.Result{}, err
		}
		if running {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "reload", Target: avahiUnit})
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		if err := mkdirs(ctx, files, avahiServices); err != nil {
			return agent.Result{}, err
		}
		if err := files.WriteFile(ctx, avahiServiceFile, content, 0o644, system.Owner{}); err != nil {
			return agent.Result{}, err
		}
		if running {
			if err := env.System.Units.Reload(ctx, avahiUnit); err != nil {
				return agent.Result{}, fmt.Errorf("avahi-daemon didn't read the shares' service again: %w", err)
			}
		}
		return agent.Changed(effects...), nil
	},
})

// RemoveBonjour stops announcing the shares to Macs: it removes the
// module's service file and has Avahi read its services again when it
// runs.
var RemoveBonjour = agent.Register(agent.Def[agent.Empty, agent.Result]{
	Name:        "shares.RemoveBonjour",
	Summary:     "Stop announcing the shares to Macs",
	Description: "Removes the service Avahi announces the server and its shares with. Nothing happens when there is none.",
	Effects: func(agent.Empty) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: avahiServiceFile}}
	},
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (agent.Result, error) {
		files := env.System.Files
		if _, err := files.Stat(ctx, avahiServiceFile); errors.Is(err, system.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return agent.Unchanged(), nil
		} else if err != nil {
			return agent.Result{}, err
		}
		effect := system.Effect{Type: system.EffectFile, Action: "delete", Target: avahiServiceFile}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if err := files.Remove(ctx, avahiServiceFile); err != nil {
			return agent.Result{}, err
		}
		running, err := unitActive(ctx, env, avahiUnit)
		if err != nil {
			return agent.Result{}, err
		}
		if running {
			if err := env.System.Units.Reload(ctx, avahiUnit); err != nil {
				return agent.Result{}, fmt.Errorf("avahi-daemon didn't read its services again: %w", err)
			}
		}
		return agent.Changed(effect), nil
	},
})

// avahiClaimNote is what the note that Racksail installed Avahi says.
const avahiClaimNote = "# Racksail installed Avahi to announce the shares to Macs. The shares module stops Avahi\n" +
	"# once it announces nothing; remove this file to keep Avahi running then.\n"

// ClaimAvahi notes, before the first share reached over SMB installs
// Avahi, that Racksail is installing it. An Avahi already there is someone
// else's, which the module never stops.
var ClaimAvahi = agent.Register(agent.Def[agent.Empty, agent.Result]{
	Name:    "shares.ClaimAvahi",
	Summary: "Note that Racksail installs Avahi",
	Description: "Before the shares module installs Avahi, writes /etc/avahi/racksail-shares to note that Racksail installed it " +
		"for the shares, so the module stops it once it announces nothing. Nothing happens when Avahi is installed already, " +
		"whoever installed it, or the note is there.",
	Effects: func(agent.Empty) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: avahiClaim}}
	},
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (agent.Result, error) {
		installed, err := env.System.Packages.Installed(ctx, "avahi-daemon")
		if err != nil {
			return agent.Result{}, fmt.Errorf("asking whether Avahi is installed: %w", err)
		}
		files := env.System.Files
		if len(installed) > 0 {
			return agent.Unchanged(), nil
		}
		if _, err := files.Stat(ctx, avahiClaim); err == nil {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: avahiClaim}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if err := mkdirs(ctx, files, path.Dir(avahiClaim)); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), files.WriteFile(ctx, avahiClaim, []byte(avahiClaimNote), 0o644, system.Owner{})
	},
})

// ReleaseAvahi stops Avahi once it announces nothing, when Racksail
// installed it for the shares and no service but the shares' was ever
// given it to announce. Avahi that came some other way, or that announces
// something else, keeps running without the shares.
var ReleaseAvahi = agent.Register(agent.Def[agent.Empty, agent.Result]{
	Name:    "shares.ReleaseAvahi",
	Summary: "Stop Avahi when it announces nothing",
	Description: "Stops and disables Avahi when Racksail installed it for the shares, as /etc/avahi/racksail-shares notes, and no " +
		"service but the shares' is in /etc/avahi/services. Avahi installed some other way, or that announces something else, " +
		"keeps running. Nothing happens when it is stopped already.",
	Effects: func(agent.Empty) []system.Effect {
		return []system.Effect{
			{Type: system.EffectService, Action: "stop", Target: avahiUnit},
			{Type: system.EffectService, Action: "stop", Target: avahiSocketUnit},
		}
	},
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (agent.Result, error) {
		files := env.System.Files
		if _, err := files.Stat(ctx, avahiClaim); errors.Is(err, system.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return agent.Unchanged(), nil
		} else if err != nil {
			return agent.Result{}, err
		}
		entries, err := files.ReadDir(ctx, avahiServices)
		if err != nil && !errors.Is(err, system.ErrNotFound) && !errors.Is(err, fs.ErrNotExist) {
			return agent.Result{}, err
		}
		for _, e := range entries {
			if name := path.Base(e.Path); strings.HasSuffix(name, ".service") && name != path.Base(avahiServiceFile) {
				return agent.Unchanged(), nil
			}
		}
		return stopUnits(ctx, env, []string{avahiUnit, avahiSocketUnit})
	},
})

// usedElsewhere reports whether another module runs a unit, as the state
// rd plans has them, so the shares never stop it.
func (m *Module) usedElsewhere(ctx context.Context, rd store.Reader, unit string) (bool, error) {
	svc := m.services()
	if svc == nil || svc.Modules == nil {
		return false, nil
	}
	shared, err := svc.Modules.Shared(ctx, rd, moduleID)
	if err != nil {
		return false, err
	}
	_, used := shared.Unit(unit)
	return used, nil
}

// wsddEffects are what installing the release does.
func wsddEffects() []system.Effect {
	return []system.Effect{
		{Type: system.EffectDownload, Action: "download", Target: "wsdd " + wsddRelease.Version, Source: wsddSource.URL, DownloadBytes: wsddSource.Size},
		{Type: system.EffectFile, Action: "unpack", Target: modules.RuntimeDir(upstreamWSDD, wsddRelease.Version), DiskBytes: wsddSource.Size},
	}
}

// InstallWSDD installs the wsdd release Racksail pins.
var InstallWSDD = agent.Register(agent.Def[agent.Empty, agent.Result]{
	Name:    "shares.InstallWSDD",
	Summary: "Install wsdd",
	Description: "Downloads the wsdd release Racksail pins, one Python file, from the project's repository on GitHub, checks it against the " +
		"SHA-256 pinned in Racksail, keeps it in a directory of its release under /opt/racksail/runtimes/wsdd and removes older releases. " +
		"Nothing happens when the release is there already.",
	Effects: func(agent.Empty) []system.Effect { return wsddEffects() },
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (agent.Result, error) {
		files := env.System.Files
		dir := modules.RuntimeDir(upstreamWSDD, wsddRelease.Version)
		entries, err := files.ReadDir(ctx, path.Dir(dir))
		if err != nil && !errors.Is(err, system.ErrNotFound) && !errors.Is(err, fs.ErrNotExist) {
			return agent.Result{}, err
		}
		var effects []system.Effect
		installed := slices.ContainsFunc(entries, func(e system.FileInfo) bool { return e.Path == dir })
		if !installed {
			effects = wsddEffects()
		}
		var older []string
		for _, e := range entries {
			if e.Path != dir {
				older = append(older, e.Path)
				effects = append(effects, system.Effect{Type: system.EffectFile, Action: "remove", Target: e.Path})
			}
		}
		if len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		if !installed {
			ctx, cancel := context.WithTimeout(ctx, wsddDownload)
			defer cancel()
			if err := env.System.Packages.InstallArchive(ctx, system.Archive{
				URL: wsddSource.URL, SHA256: wsddSource.SHA256, Size: wsddSource.Size, Format: system.FormatFile, File: wsddFile, Dest: dir,
			}); err != nil {
				return agent.Result{}, err
			}
		}
		for _, p := range older {
			if err := files.RemoveAll(ctx, p); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effects...), nil
	},
})

// wsddUnitFile renders the unit that runs wsdd: sandboxed as a user of its
// own, binding WS-Discovery's port and the HTTP its metadata is fetched
// over alone, and naming the workgroup Windows computers see the server
// in. Python runs isolated, so nothing but its own library is imported.
// wsdd asks the system for any free port to send from unless it is told
// one, which the sandbox refuses: it would go on without, but log that the
// port is taken for each of the server's addresses.
func wsddUnitFile(workgroup string) ([]byte, error) {
	if workgroup == "" {
		workgroup = "WORKGROUP"
	}
	return system.ServiceSpec{
		Description: "Announces the server to Windows computers with WS-Discovery",
		After:       []string{"network-online.target"},
		Wants:       []string{"network-online.target"},
		ExecStart:   []string{pythonBinary, "-I", wsddScript(), "--shortlog", "--source-port", strconv.Itoa(wsdHTTPPort), "--workgroup", workgroup},
		Restart:     "on-failure", RestartDelay: 5 * time.Second,
		SyslogIdentifier: "racksail-wsdd",
		Sandbox: &system.Sandbox{
			User:            wsddUser,
			SocketBindAllow: []string{fmt.Sprintf("udp:%d", wsdPort), fmt.Sprintf("udp:%d", wsdHTTPPort), fmt.Sprintf("tcp:%d", wsdHTTPPort)},
		},
		WantedBy: []string{"multi-user.target"},
	}.Render()
}

// WSDDInput is what wsdd announces.
type WSDDInput struct {
	Workgroup string `json:"workgroup,omitempty" doc:"The workgroup Windows computers see the server in; WORKGROUP when left out"`
}

// Validate implements agent.Input.
func (in WSDDInput) Validate() error {
	if in.Workgroup != "" && !sambaWorkgroup.MatchString(in.Workgroup) {
		return fmt.Errorf("%q isn't a workgroup: %w", in.Workgroup, system.ErrInvalid)
	}
	return nil
}

// ApplyWSDD installs the unit that runs wsdd, rendered here from the
// workgroup, and restarts wsdd when it runs and the unit changed, so
// Windows sees the server in its new workgroup.
var ApplyWSDD = agent.Register(agent.Def[WSDDInput, agent.Result]{
	Name:    "shares.ApplyWSDD",
	Summary: "Set up announcing the server to Windows",
	Description: "Installs the unit that runs wsdd, which announces the server to Windows computers with WS-Discovery in the " +
		"workgroup given, sandboxed as its own user, and restarts it when it runs and the unit changed. It doesn't start it.",
	Effects: func(in WSDDInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: system.UnitDir + "/" + wsddUnit}}
	},
	Run: func(ctx context.Context, env *agent.Env, in WSDDInput) (agent.Result, error) {
		content, err := wsddUnitFile(in.Workgroup)
		if err != nil {
			return agent.Result{}, err
		}
		res, err := invoke[agent.Result](ctx, env, agent.EnsureUnit, agent.EnsureUnitInput{Name: wsddUnit, Content: content})
		if err != nil || !res.Changed {
			return res, err
		}
		running, err := unitActive(ctx, env, wsddUnit)
		if err != nil || !running {
			return res, err
		}
		res.Effects = append(res.Effects, system.Effect{Type: system.EffectService, Action: "restart", Target: wsddUnit})
		if env.Check {
			return res, nil
		}
		return res, env.System.Units.Restart(ctx, wsddUnit)
	},
})

// invoke runs another operation from within one of the module's, with
// the same environment.
func invoke[Out any](ctx context.Context, env *agent.Env, op agent.Entry, in any) (Out, error) {
	var out Out
	raw, err := json.Marshal(in)
	if err != nil {
		return out, err
	}
	res, err := op.Invoke(ctx, env, raw)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(res, &out)
}
