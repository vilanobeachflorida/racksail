package dns

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	mdns "github.com/miekg/dns"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The programs and units the operations work with, as Debian 13 installs
// them.
const (
	knotcPath        = "/usr/sbin/knotc"
	keymgrPath       = "/usr/sbin/keymgr"
	kzonecheckPath   = "/usr/bin/kzonecheck"
	unboundCheckPath = "/usr/sbin/unbound-checkconf"
	knotUnit         = "knot.service"
	knotUser         = "knot"
	unboundUnit      = "unbound.service"
	knotDir          = "/etc/knot"
	unboundDir       = "/etc/unbound"
	maxZoneContent   = 32 << 20
	maxConfig        = 16 << 20
)

// Errors of the agent's DNS operations.
var (
	ErrKnotMissing     = i18n.Define("dns.knot_missing", http.StatusConflict, "Knot DNS isn't installed on this server yet.")
	ErrKnotStopped     = i18n.Define("dns.knot_stopped", http.StatusConflict, "Knot DNS isn't running, so it can't {what}.")
	ErrKnotFailed      = i18n.Define("dns.knot_failed", http.StatusBadGateway, "Knot DNS couldn't {what}: {reason}.")
	ErrZoneRefused     = i18n.Define("dns.zone_refused", http.StatusUnprocessableEntity, "Knot DNS refused the file of {zone}: {reason}.")
	ErrConfigRefused   = i18n.Define("dns.config_refused", http.StatusUnprocessableEntity, "{service} refused its new configuration, so the previous one stays: {reason}.")
	ErrUnboundMissing  = i18n.Define("dns.unbound_missing", http.StatusConflict, "Unbound isn't installed on this server yet.")
	ErrResolverRestore = i18n.Define("dns.resolver_restore", http.StatusConflict, "The server's resolver settings from before couldn't be put back: {reason}.")
)

func init() {
	// The services the module controls with the core's unit operations.
	agent.AllowUnit(knotUnit)
	agent.AllowUnit(unboundUnit)
}

// knotOwner owns what Knot DNS reads: root writes it, the knot group reads.
var knotOwner = system.Owner{User: "root", Group: knotUser}

func unitActive(ctx context.Context, env *agent.Env, unit string) bool {
	st, err := env.System.Units.Status(ctx, unit)
	return err == nil && st.Active()
}

func runProgram(ctx context.Context, env *agent.Env, program string, args ...string) (system.Output, error) {
	return env.System.Exec.Run(ctx, system.Command{Path: program, Args: args, Timeout: 2 * time.Minute})
}

// runKeymgr runs keymgr as Knot DNS's own user, as Knot's documentation
// asks, so nothing it opens in the key database ends up owned by root.
func runKeymgr(ctx context.Context, env *agent.Env, args ...string) (system.Output, error) {
	return env.System.Exec.Run(ctx, system.Command{Path: keymgrPath, Args: args, User: knotUser, Timeout: 2 * time.Minute})
}

// reason keeps what a program said about a failure short enough for a
// message.
func reason(out system.Output, err error) string {
	text := strings.TrimSpace(string(out.Stderr))
	if text == "" {
		text = strings.TrimSpace(string(out.Stdout))
	}
	if text == "" && err != nil {
		var ee *system.ExitError
		if errors.As(err, &ee) {
			text = strings.TrimSpace(ee.Stderr)
		}
		if text == "" {
			text = err.Error()
		}
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 3 {
		lines = append(lines[:3], "…")
	}
	text = strings.Join(lines, " ")
	if len(text) > 400 {
		text = text[:400] + "…"
	}
	return text
}

// readOptional reads a file that may be missing.
func readOptional(ctx context.Context, f system.Files, p string, max int64) ([]byte, bool, error) {
	data, err := f.ReadFile(ctx, p, max)
	switch {
	case errors.Is(err, system.ErrNotFound):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	return data, true, nil
}

// knotFiles returns the view of /etc/knot the operations write through,
// or nil when Knot DNS isn't installed.
func knotFiles(ctx context.Context, env *agent.Env) (system.Files, error) {
	if _, err := env.System.Files.Stat(ctx, knotDir); errors.Is(err, system.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return env.System.Files.Beneath(knotDir), nil
}

// ensureZonesDir makes the directory zone files are in.
func ensureZonesDir(ctx context.Context, env *agent.Env, f system.Files) (bool, error) {
	if _, err := f.Stat(ctx, KnotZonesDir); err == nil {
		return false, nil
	} else if !errors.Is(err, system.ErrNotFound) {
		return false, err
	}
	if env.Check {
		return true, nil
	}
	return true, f.Mkdir(ctx, KnotZonesDir, 0o750, knotOwner)
}

// ServerConfigInput is Knot DNS's configuration.
type ServerConfigInput struct {
	Config KnotConfig `json:"config" doc:"The configuration to write"`
	// Optional skips a server without Knot DNS, as when the last zone goes
	// after its software was removed.
	Optional bool `json:"optional,omitempty" doc:"Do nothing when Knot DNS isn't installed"`
}

// Validate implements agent.Input.
func (in ServerConfigInput) Validate() error { return in.Config.Validate() }

func reloadKnot(ctx context.Context, env *agent.Env, restart bool) error {
	if restart {
		return env.System.Units.Restart(ctx, knotUnit)
	}
	if out, err := runProgram(ctx, env, knotcPath, "reload"); err != nil {
		return ErrKnotFailed.New("what", "reload its configuration", "reason", reason(out, err))
	}
	return nil
}

// ApplyServerConfig writes knot.conf.
var ApplyServerConfig = agent.Register(agent.Def[ServerConfigInput, agent.Result]{
	Name:    "dns.ApplyServerConfig",
	Summary: "Configure Knot DNS",
	Description: "Renders knot.conf from typed settings and puts it in place once knotc conf-check accepts it, then has a running Knot DNS " +
		"reload it, or restart when the addresses it answers on changed. When that fails, the previous configuration is put back.",
	// The configuration carries the zones' transfer keys.
	Sensitive: true,
	Effects: func(in ServerConfigInput) []system.Effect {
		return []system.Effect{
			{Type: system.EffectFile, Action: "write", Target: KnotConfigFile},
			{Type: system.EffectService, Action: "reload", Target: knotUnit},
		}
	},
	Run: func(ctx context.Context, env *agent.Env, in ServerConfigInput) (agent.Result, error) {
		content := in.Config.Render()
		write := system.Effect{Type: system.EffectFile, Action: "write", Target: KnotConfigFile, DiskBytes: int64(len(content))}
		f, err := knotFiles(ctx, env)
		if err != nil {
			return agent.Result{}, err
		}
		if f == nil {
			switch {
			case in.Optional:
				return agent.Unchanged(), nil
			case env.Check:
				return agent.Changed(write), nil
			}
			return agent.Result{}, ErrKnotMissing.New()
		}
		var effects []system.Effect
		made, err := ensureZonesDir(ctx, env, f)
		if err != nil {
			return agent.Result{}, err
		}
		if made {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "create", Target: KnotZonesDir})
		}
		old, had, err := readOptional(ctx, f, KnotConfigFile, maxConfig)
		if err != nil {
			return agent.Result{}, err
		}
		if had && bytes.Equal(old, content) {
			env.RememberFile(ctx, KnotConfigFile, content)
			return agent.Result{Changed: len(effects) > 0, Effects: effects}, nil
		}
		running := unitActive(ctx, env, knotUnit)
		restart := running && serverSection(old) != serverSection(content)
		effects = append(effects, write)
		if running {
			action := "reload"
			if restart {
				action = "restart"
			}
			effects = append(effects, system.Effect{Type: system.EffectService, Action: action, Target: knotUnit})
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		tmp := tempName(KnotConfigFile)
		if err := f.WriteFile(ctx, tmp, content, 0o640, knotOwner); err != nil {
			return agent.Result{}, err
		}
		if out, err := runProgram(ctx, env, knotcPath, "-c", tmp, "conf-check"); err != nil {
			_ = f.Remove(ctx, tmp)
			return agent.Result{}, ErrConfigRefused.New("service", "Knot DNS", "reason", reason(out, err))
		}
		if err := f.Rename(ctx, tmp, KnotConfigFile); err != nil {
			return agent.Result{}, err
		}
		env.RememberFile(ctx, KnotConfigFile, content)
		if running {
			if err := reloadKnot(ctx, env, restart); err != nil {
				if had {
					if werr := f.WriteFile(ctx, KnotConfigFile, old, 0o640, knotOwner); werr == nil {
						env.RememberFile(ctx, KnotConfigFile, old)
						_ = reloadKnot(ctx, env, restart)
					}
				}
				return agent.Result{}, ErrConfigRefused.New("service", "Knot DNS", "reason", i18n.From(err).Message)
			}
			// A restart loads every zone's file again.
			if restart {
				restoreAllChallenges(ctx, env)
			}
		}
		return agent.Changed(effects...), nil
	},
})

// ZoneInput names a zone.
type ZoneInput struct {
	Zone string `json:"zone" doc:"The zone's name" example:"example.com"`
}

// Validate implements agent.Input.
func (in ZoneInput) Validate() error {
	if !validZoneName(in.Zone) {
		return fmt.Errorf("%q isn't a zone's name", in.Zone)
	}
	return nil
}

// PublishZoneInput is a zone's file.
type PublishZoneInput struct {
	Zone    string `json:"zone" doc:"The zone's name" example:"example.com"`
	Content string `json:"content" doc:"The zone's file, as Racksail renders it"`
	// Owner is the zone's resource, which the reconciles of its records
	// publish the file for too.
	Owner store.ID `json:"owner,omitempty" doc:"The zone's resource, which drift on the file is reported on; the resource the call is made for when left out"`
}

// Validate implements agent.Input.
func (in PublishZoneInput) Validate() error {
	if err := (ZoneInput{Zone: in.Zone}).Validate(); err != nil {
		return err
	}
	if in.Owner != "" && !in.Owner.Valid() {
		return fmt.Errorf("%q isn't a resource's ID", in.Owner)
	}
	switch {
	case len(in.Content) > maxZoneContent:
		return fmt.Errorf("the zone file is larger than %d MB", maxZoneContent>>20)
	case strings.ContainsRune(in.Content, 0):
		return errors.New("the zone file holds a NUL byte")
	}
	return checkDirectives(in.Content)
}

// checkDirectives refuses every directive of a zone file but $ORIGIN and
// $TTL, the only ones Racksail writes: kzonecheck and Knot DNS follow
// $INCLUDE to any file they can open, and the panel isn't trusted to name
// files. A directive is a line's first word, with or without blanks before
// it, which is stricter than zone file parsers are.
func checkDirectives(content string) error {
	for n, line := range strings.Split(content, "\n") {
		words := strings.Fields(line)
		if len(words) == 0 || !strings.HasPrefix(words[0], "$") {
			continue
		}
		switch strings.ToUpper(words[0]) {
		case "$ORIGIN", "$TTL":
		default:
			return fmt.Errorf("line %d of the zone file has the directive %.20q, which zone files here don't use", n+1, words[0])
		}
	}
	return nil
}

var serialPattern = regexp.MustCompile(`serial: ([0-9]+|none)`)

// zoneSerial asks Knot DNS which serial it serves for a zone: none when it
// couldn't load the zone, and known false when it isn't configured.
func zoneSerial(ctx context.Context, env *agent.Env, zone string) (serial string, known bool) {
	out, err := runProgram(ctx, env, knotcPath, "zone-status", zone, "+serial")
	if err != nil {
		return "", false
	}
	m := serialPattern.FindStringSubmatch(string(out.Stdout))
	if m == nil {
		return "none", true
	}
	return m[1], true
}

// PublishZone writes a zone's file and has Knot DNS load it.
var PublishZone = agent.Register(agent.Def[PublishZoneInput, agent.Result]{
	Name:    "dns.PublishZone",
	Summary: "Publish a zone's file",
	Description: "Writes a zone's file once kzonecheck accepts it and has a running Knot DNS load it, which signs what changed. " +
		"Nothing happens when Knot DNS already serves the file as it is.",
	Effects: func(in PublishZoneInput) []system.Effect {
		return []system.Effect{
			{Type: system.EffectFile, Action: "write", Target: zoneFilePath(in.Zone), DiskBytes: int64(len(in.Content))},
			{Type: system.EffectService, Action: "reload", Target: knotUnit, Detail: in.Zone},
		}
	},
	Run: func(ctx context.Context, env *agent.Env, in PublishZoneInput) (agent.Result, error) {
		file := zoneFilePath(in.Zone)
		content := []byte(in.Content)
		write := system.Effect{Type: system.EffectFile, Action: "write", Target: file, DiskBytes: int64(len(content))}
		reload := system.Effect{Type: system.EffectService, Action: "reload", Target: knotUnit, Detail: in.Zone}
		f, err := knotFiles(ctx, env)
		if err != nil {
			return agent.Result{}, err
		}
		if f == nil {
			if env.Check {
				return agent.Changed(write), nil
			}
			return agent.Result{}, ErrKnotMissing.New()
		}
		if _, err := ensureZonesDir(ctx, env, f); err != nil {
			return agent.Result{}, err
		}
		old, had, err := readOptional(ctx, f, file, maxZoneContent)
		if err != nil {
			return agent.Result{}, err
		}
		running := unitActive(ctx, env, knotUnit)
		if had && bytes.Equal(old, content) {
			env.RememberFileFor(ctx, in.Owner, file, content)
			// A file Knot DNS couldn't load before is loaded again.
			if serial, known := zoneSerial(ctx, env, in.Zone); !running || !known || serial != "none" {
				return agent.Unchanged(), nil
			}
			if env.Check {
				return agent.Changed(reload), nil
			}
			if out, err := runProgram(ctx, env, knotcPath, "-b", "zone-reload", in.Zone); err != nil {
				return agent.Result{}, ErrZoneRefused.New("zone", in.Zone, "reason", reason(out, err))
			}
			restoreChallenges(ctx, env, in.Zone)
			return agent.Changed(reload), nil
		}
		effects := []system.Effect{write}
		if running {
			effects = append(effects, reload)
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		tmp := tempName(file)
		if err := f.WriteFile(ctx, tmp, content, 0o640, knotOwner); err != nil {
			return agent.Result{}, err
		}
		// kzonecheck runs as Knot DNS's own user, which may read only what
		// Knot DNS may.
		check := system.Command{Path: kzonecheckPath, Args: []string{"-o", in.Zone, "-d", "off", tmp}, User: knotUser, Timeout: 2 * time.Minute}
		if out, err := env.System.Exec.Run(ctx, check); err != nil {
			_ = f.Remove(ctx, tmp)
			return agent.Result{}, ErrZoneRefused.New("zone", in.Zone, "reason", reason(out, err))
		}
		if err := f.Rename(ctx, tmp, file); err != nil {
			return agent.Result{}, err
		}
		env.RememberFileFor(ctx, in.Owner, file, content)
		if running {
			// A zone Knot DNS doesn't know yet is loaded when the
			// configuration that names it is.
			if _, known := zoneSerial(ctx, env, in.Zone); known {
				if out, err := runProgram(ctx, env, knotcPath, "-b", "zone-reload", in.Zone); err != nil {
					return agent.Result{}, ErrZoneRefused.New("zone", in.Zone, "reason", reason(out, err))
				}
				restoreChallenges(ctx, env, in.Zone)
			}
		}
		return agent.Changed(effects...), nil
	},
})

func noSuchZone(out system.Output, err error) bool {
	return strings.Contains(reason(out, err), "no such zone")
}

// RemoveZone removes a zone's file and what Knot DNS kept of it.
var RemoveZone = agent.Register(agent.Def[ZoneInput, agent.Result]{
	Name:    "dns.RemoveZone",
	Summary: "Remove a zone's file",
	Description: "Removes the file of a zone Knot DNS no longer serves, with its journal and timers. The zone's DNSSEC keys stay, " +
		"so a zone brought back, as undoing its deletion does, keeps the DS record its parent has.",
	Effects: func(in ZoneInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: zoneFilePath(in.Zone)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ZoneInput) (agent.Result, error) {
		file := zoneFilePath(in.Zone)
		f, err := knotFiles(ctx, env)
		if err != nil || f == nil {
			return agent.Unchanged(), err
		}
		if _, err := f.Stat(ctx, file); errors.Is(err, system.ErrNotFound) {
			env.Forget(ctx, file)
			return agent.Unchanged(), nil
		} else if err != nil {
			return agent.Result{}, err
		}
		effect := system.Effect{Type: system.EffectFile, Action: "delete", Target: file}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if unitActive(ctx, env, knotUnit) {
			if out, err := runProgram(ctx, env, knotcPath, "-f", "zone-purge", in.Zone, "+orphan", "+journal", "+timers"); err != nil && !noSuchZone(out, err) {
				return agent.Result{}, ErrKnotFailed.New("what", "forget "+in.Zone, "reason", reason(out, err))
			}
		}
		if err := f.Remove(ctx, file); err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		env.Forget(ctx, file)
		if err := writeChallenges(ctx, env, in.Zone, nil); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// Zone controls.
const (
	ControlSign         = "sign"
	ControlRollKSK      = "roll-ksk"
	ControlRollZSK      = "roll-zsk"
	ControlKSKSubmitted = "ksk-submitted"
	ControlNotify       = "notify"
)

// ZoneControlInput asks Knot DNS to do something with a zone.
type ZoneControlInput struct {
	Zone   string `json:"zone" doc:"The zone's name" example:"example.com"`
	Action string `json:"action" enum:"sign,roll-ksk,roll-zsk,ksk-submitted,notify" doc:"What to do: sign the zone again, start a key rollover, say the parent has the new DS record, or notify the secondaries"`
}

// Validate implements agent.Input.
func (in ZoneControlInput) Validate() error {
	if err := (ZoneInput{Zone: in.Zone}).Validate(); err != nil {
		return err
	}
	if _, ok := controls[in.Action]; !ok {
		return fmt.Errorf("unknown zone action %q", in.Action)
	}
	return nil
}

// controls are the knotc commands of each action, and what they do in
// words.
var controls = map[string]struct {
	args func(zone string) []string
	what string
}{
	ControlSign:         {func(z string) []string { return []string{"-b", "zone-sign", z} }, "sign the zone"},
	ControlRollKSK:      {func(z string) []string { return []string{"-b", "zone-key-rollover", z, "ksk"} }, "start a key-signing key rollover"},
	ControlRollZSK:      {func(z string) []string { return []string{"-b", "zone-key-rollover", z, "zsk"} }, "start a zone-signing key rollover"},
	ControlKSKSubmitted: {func(z string) []string { return []string{"zone-ksk-submitted", z} }, "carry on with the key rollover"},
	ControlNotify:       {func(z string) []string { return []string{"zone-notify", z} }, "notify the secondaries"},
}

// ZoneControl runs one of a zone's actions in Knot DNS.
var ZoneControl = agent.Register(agent.Def[ZoneControlInput, agent.Result]{
	Name:    "dns.ZoneControl",
	Summary: "Act on a zone in Knot DNS",
	Description: "Has Knot DNS sign a zone again, start a key rollover, carry on with a key-signing key rollover once the parent " +
		"has the new DS record, or notify the zone's secondaries.",
	Effects: func(in ZoneControlInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: in.Action, Target: knotUnit, Detail: in.Zone}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ZoneControlInput) (agent.Result, error) {
		c := controls[in.Action]
		effect := system.Effect{Type: system.EffectService, Action: in.Action, Target: knotUnit, Detail: in.Zone}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if !unitActive(ctx, env, knotUnit) {
			return agent.Result{}, ErrKnotStopped.New("what", c.what)
		}
		if out, err := runProgram(ctx, env, knotcPath, c.args(in.Zone)...); err != nil {
			return agent.Result{}, ErrKnotFailed.New("what", c.what, "reason", reason(out, err))
		}
		return agent.Changed(effect), nil
	},
})

// ZoneKeysInput asks for a zone's keys.
type ZoneKeysInput struct {
	Zone string `json:"zone" doc:"The zone's name" example:"example.com"`
	// Wait gives Knot DNS a few seconds to make the keys of a zone it
	// just started signing.
	Wait bool `json:"wait,omitempty" doc:"Wait a few seconds for the keys of a zone that was just signed for the first time"`
}

// Validate implements agent.Input.
func (in ZoneKeysInput) Validate() error { return ZoneInput{Zone: in.Zone}.Validate() }

// ZoneKeysOutput is what Knot DNS says of a zone's keys.
type ZoneKeysOutput struct {
	Running bool      `json:"running" doc:"Whether Knot DNS runs"`
	Serial  uint32    `json:"serial,omitempty" doc:"The serial it serves"`
	Keys    []ZoneKey `json:"keys,omitempty" doc:"The zone's keys"`
	// DS are those of active key-signing keys, and WaitingDS those of keys
	// that wait for theirs at the parent.
	DS        []string `json:"ds,omitempty" doc:"The DS records of the active key-signing keys"`
	WaitingDS []string `json:"waitingDs,omitempty" doc:"The DS records of the key-signing keys waiting for them at the parent"`
}

// ZoneKeys reads a zone's keys and DS records.
var ZoneKeys = agent.Register(agent.Def[ZoneKeysInput, ZoneKeysOutput]{
	Name:        "dns.ZoneKeys",
	Summary:     "Read a zone's DNSSEC keys",
	Description: "Lists a zone's signing keys with keymgr, where each is in its life, and the DS records of its key-signing keys.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in ZoneKeysInput) (ZoneKeysOutput, error) {
		var out ZoneKeysOutput
		if !unitActive(ctx, env, knotUnit) {
			return out, nil
		}
		out.Running = true
		if serial, known := zoneSerial(ctx, env, in.Zone); known && serial != "none" {
			n, _ := strconv.ParseUint(serial, 10, 32)
			out.Serial = uint32(n)
		}
		now := time.Now()
		for attempt := 0; ; attempt++ {
			list, err := runKeymgr(ctx, env, "-c", KnotConfigFile, in.Zone, "list")
			if err == nil {
				out.Keys = parseKeyList(string(list.Stdout), now)
			}
			if len(out.Keys) > 0 || !in.Wait || attempt >= 10 {
				break
			}
			select {
			case <-ctx.Done():
				return out, ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
		}
		if len(out.Keys) == 0 {
			return out, nil
		}
		ds, err := runKeymgr(ctx, env, "-c", KnotConfigFile, in.Zone, "ds")
		if err != nil {
			return out, ErrKnotFailed.New("what", "list the DS records of "+in.Zone, "reason", reason(ds, err))
		}
		states := map[uint16]string{}
		for _, k := range out.Keys {
			if k.KSK {
				states[k.Tag] = k.State
			}
		}
		for _, d := range parseDS(string(ds.Stdout)) {
			tag, _ := strconv.ParseUint(strings.Fields(d)[0], 10, 16)
			switch states[uint16(tag)] {
			case "active", "retiring":
				out.DS = append(out.DS, d)
			case "ready", "published":
				out.WaitingDS = append(out.WaitingDS, d)
			}
		}
		return out, nil
	},
})

// parseKeyList reads keymgr list: one key a line, as its ID and key=value
// pairs, with times as Unix seconds or RFC 3339.
func parseKeyList(text string, now time.Time) []ZoneKey {
	var keys []ZoneKey
	for _, line := range strings.Split(text, "\n") {
		fields := map[string]string{}
		for _, f := range strings.Fields(line) {
			if k, v, ok := strings.Cut(f, "="); ok {
				fields[k] = v
			}
		}
		tag, err := strconv.ParseUint(fields["tag"], 10, 16)
		if err != nil {
			continue
		}
		alg, _ := strconv.ParseUint(fields["algorithm"], 10, 8)
		at := func(name string) *time.Time {
			v := fields[name]
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				if n == 0 {
					return nil
				}
				t := time.Unix(n, 0).UTC()
				return &t
			}
			if t, err := time.Parse(time.RFC3339, v); err == nil {
				t = t.UTC()
				return &t
			}
			return nil
		}
		k := ZoneKey{Tag: uint16(tag), Algorithm: uint8(alg), KSK: fields["ksk"] == "yes", CreatedAt: at("created"), ActiveAt: at("active"), RetireAt: at("retire")}
		reached := func(name string) bool { t := at(name); return t != nil && !t.After(now) }
		switch {
		case reached("remove"):
			continue
		case reached("retire"), reached("retire-active"), reached("post-active"):
			k.State = "retiring"
		case reached("active"):
			k.State = "active"
		case reached("ready"):
			k.State = "ready"
		default:
			k.State = "published"
		}
		if k.CreatedAt == nil {
			k.CreatedAt = at("publish")
		}
		keys = append(keys, k)
	}
	return keys
}

// parseDS reads the DS records keymgr writes, one a line, into values as
// specs keep them.
func parseDS(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		rr, err := mdns.NewRR(line)
		if err != nil || rr == nil {
			continue
		}
		if d, ok := rr.(*mdns.DS); ok {
			out = append(out, fmt.Sprintf("%d %d %d %s", d.KeyTag, d.Algorithm, d.DigestType, strings.ToUpper(d.Digest)))
		}
	}
	return out
}

// ChallengeInput is a DNS-01 challenge record.
type ChallengeInput struct {
	Zone string `json:"zone" doc:"The zone the record goes in" example:"example.com"`
	Name string `json:"name" doc:"The record's name relative to the zone, starting with _acme-challenge" example:"_acme-challenge.www"`
	// Value is the challenge's digest.
	Value  string `json:"value" doc:"The TXT value the certificate authority checks"`
	Remove bool   `json:"remove,omitempty" doc:"Take the record away again"`
}

var challengeValue = regexp.MustCompile(`^[A-Za-z0-9_+/=-]{1,255}$`)

// Validate implements agent.Input.
func (in ChallengeInput) Validate() error {
	if err := (ZoneInput{Zone: in.Zone}).Validate(); err != nil {
		return err
	}
	if !validRelativeName(in.Name) || (in.Name != "_acme-challenge" && !strings.HasPrefix(in.Name, "_acme-challenge.")) {
		return fmt.Errorf("%q isn't a challenge record's name", in.Name)
	}
	if !challengeValue.MatchString(in.Value) {
		return errors.New("a challenge's value is the digest the certificate authority sent")
	}
	return nil
}

// PresentChallenge adds or removes a DNS-01 challenge record in a zone
// Knot DNS serves, as a change to the zone it signs at once.
var PresentChallenge = agent.Register(agent.Def[ChallengeInput, agent.Result]{
	Name:    "dns.PresentChallenge",
	Summary: "Publish a certificate challenge record",
	Description: "Adds a TXT record of a DNS-01 challenge to a zone Knot DNS serves, or takes it away, through a zone transaction, so it is signed " +
		"and served at once. The zone's file doesn't change; the agent keeps the record and puts it back when the file is loaded again, " +
		"until it is taken away or is 15 minutes old.",
	Effects: func(in ChallengeInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "update", Target: knotUnit, Detail: absoluteName(in.Name, in.Zone) + " TXT"}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ChallengeInput) (agent.Result, error) {
		owner := absoluteName(in.Name, in.Zone) + "."
		effect := system.Effect{Type: system.EffectService, Action: "update", Target: knotUnit, Detail: absoluteName(in.Name, in.Zone) + " TXT"}
		if !unitActive(ctx, env, knotUnit) {
			if env.Check {
				return agent.Changed(effect), nil
			}
			return agent.Result{}, ErrKnotStopped.New("what", "publish the challenge record")
		}
		quoted := `"` + in.Value + `"`
		present := false
		if out, err := runProgram(ctx, env, knotcPath, "zone-read", in.Zone, owner, "TXT"); err == nil {
			present = strings.Contains(string(out.Stdout), quoted)
		}
		if present != in.Remove {
			return agent.Unchanged(), nil
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if out, err := runProgram(ctx, env, knotcPath, "zone-begin", in.Zone); err != nil {
			return agent.Result{}, ErrKnotFailed.New("what", "change "+in.Zone, "reason", reason(out, err))
		}
		args := []string{"zone-set", in.Zone, owner, "60", "TXT", quoted}
		if in.Remove {
			args = []string{"zone-unset", in.Zone, owner, "TXT", quoted}
		}
		out, err := runProgram(ctx, env, knotcPath, args...)
		if err == nil {
			out, err = runProgram(ctx, env, knotcPath, "zone-commit", in.Zone)
		}
		if err != nil {
			_, _ = runProgram(ctx, env, knotcPath, "zone-abort", in.Zone)
			return agent.Result{}, ErrKnotFailed.New("what", "change "+in.Zone, "reason", reason(out, err))
		}
		if err := keepChallenge(ctx, env, in); err != nil && env.Log != nil {
			env.Log.Warn("keeping a challenge record for when its zone loads again", "zone", in.Zone, "error", err)
		}
		return agent.Changed(effect), nil
	},
})

// Challenge records live in the zone Knot DNS serves rather than in its
// file, so loading the file again drops them while a certificate authority
// may still be about to check one. PresentChallenge keeps those it added in
// the agent's own state, and PublishZone puts them back after a load, until
// they are taken away or are older than any check takes.

// challengeLife is how long a challenge record is put back after loads.
const challengeLife = 15 * time.Minute

// challengesDir keeps each zone's challenge records.
var challengesDir = path.Join(system.AgentStateDir, "dns", "challenges")

// keptChallenge is a challenge record PresentChallenge added.
type keptChallenge struct {
	Name  string    `json:"name"`
	Value string    `json:"value"`
	Added time.Time `json:"added"`
}

func challengesFile(zone string) string { return path.Join(challengesDir, zone+".json") }

// readChallenges reads the challenge records kept for a zone, leaving out
// those past their life; stale says the file holds some of those, or
// can't be read.
func readChallenges(ctx context.Context, env *agent.Env, zone string) (list []keptChallenge, stale bool, err error) {
	data, ok, err := readOptional(ctx, env.System.Files.Beneath(system.AgentStateDir), challengesFile(zone), 1<<20)
	if err != nil || !ok {
		return nil, false, err
	}
	if err := json.Unmarshal(data, &list); err != nil {
		// What can't be read is no challenge anyone waits for.
		return nil, true, nil
	}
	now := time.Now()
	live := slices.DeleteFunc(slices.Clone(list), func(c keptChallenge) bool { return now.Sub(c.Added) > challengeLife })
	return live, len(live) != len(list), nil
}

// writeChallenges keeps a zone's challenge records, removing the file with
// the last of them.
func writeChallenges(ctx context.Context, env *agent.Env, zone string, list []keptChallenge) error {
	state := env.System.Files.Beneath(system.AgentStateDir)
	file := challengesFile(zone)
	if len(list) == 0 {
		if err := state.Remove(ctx, file); err != nil && !errors.Is(err, system.ErrNotFound) {
			return err
		}
		// The directories go too once nothing else is in them.
		_ = state.Remove(ctx, challengesDir)
		_ = state.Remove(ctx, path.Dir(challengesDir))
		return nil
	}
	if err := ensureDir(ctx, env.System.Files.Beneath(path.Dir(system.AgentStateDir)), system.AgentStateDir); err != nil {
		return err
	}
	for _, dir := range []string{path.Dir(challengesDir), challengesDir} {
		if err := ensureDir(ctx, state, dir); err != nil {
			return err
		}
	}
	data, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return state.WriteFile(ctx, file, data, 0o600, system.Owner{})
}

// keepChallenge records a challenge record added to a zone, or forgets one
// taken away.
func keepChallenge(ctx context.Context, env *agent.Env, in ChallengeInput) error {
	list, _, err := readChallenges(ctx, env, in.Zone)
	if err != nil {
		return err
	}
	list = slices.DeleteFunc(list, func(c keptChallenge) bool { return c.Name == in.Name && c.Value == in.Value })
	if !in.Remove {
		list = append(list, keptChallenge{Name: in.Name, Value: in.Value, Added: time.Now().UTC()})
	}
	return writeChallenges(ctx, env, in.Zone, list)
}

// restoreChallenges puts back the challenge records a load of a zone's file
// dropped. It does its best: a record it can't put back makes that one
// check fail, which the certificate authority's client tries again.
func restoreChallenges(ctx context.Context, env *agent.Env, zone string) {
	warn := func(err error) {
		if env.Log != nil {
			env.Log.Warn("putting back the challenge records of a zone", "zone", zone, "error", err)
		}
	}
	list, stale, err := readChallenges(ctx, env, zone)
	if err != nil {
		warn(err)
		return
	}
	if stale {
		if err := writeChallenges(ctx, env, zone, list); err != nil {
			warn(err)
		}
	}
	var missing []keptChallenge
	for _, c := range list {
		owner := absoluteName(c.Name, zone) + "."
		out, err := runProgram(ctx, env, knotcPath, "zone-read", zone, owner, "TXT")
		if err != nil || !strings.Contains(string(out.Stdout), `"`+c.Value+`"`) {
			missing = append(missing, c)
		}
	}
	if len(missing) == 0 {
		return
	}
	if out, err := runProgram(ctx, env, knotcPath, "zone-begin", zone); err != nil {
		warn(errors.New(reason(out, err)))
		return
	}
	for _, c := range missing {
		owner := absoluteName(c.Name, zone) + "."
		if out, err := runProgram(ctx, env, knotcPath, "zone-set", zone, owner, "60", "TXT", `"`+c.Value+`"`); err != nil {
			_, _ = runProgram(ctx, env, knotcPath, "zone-abort", zone)
			warn(errors.New(reason(out, err)))
			return
		}
	}
	if out, err := runProgram(ctx, env, knotcPath, "zone-commit", zone); err != nil {
		_, _ = runProgram(ctx, env, knotcPath, "zone-abort", zone)
		warn(errors.New(reason(out, err)))
	}
}

// restoreAllChallenges puts back the challenge records of every zone that
// has some kept.
func restoreAllChallenges(ctx context.Context, env *agent.Env) {
	entries, err := env.System.Files.Beneath(system.AgentStateDir).ReadDir(ctx, challengesDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		zone, ok := strings.CutSuffix(path.Base(e.Path), ".json")
		if ok && validZoneName(zone) {
			restoreChallenges(ctx, env, zone)
		}
	}
}

// ResolverConfigInput is the local resolver's configuration.
type ResolverConfigInput struct {
	Config ResolverConfig `json:"config" doc:"The configuration to write"`
}

// Validate implements agent.Input.
func (in ResolverConfigInput) Validate() error { return in.Config.Validate() }

// ApplyResolverConfig writes Unbound's configuration.
var ApplyResolverConfig = agent.Register(agent.Def[ResolverConfigInput, agent.Result]{
	Name:    "dns.ApplyResolverConfig",
	Summary: "Configure the local resolver",
	Description: "Renders Unbound's settings for the server's own resolver and keeps them once unbound-checkconf accepts them, " +
		"then restarts a running Unbound. When the check fails, the previous settings stay.",
	Effects: func(in ResolverConfigInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: UnboundConfigFile}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ResolverConfigInput) (agent.Result, error) {
		content := in.Config.Render()
		write := system.Effect{Type: system.EffectFile, Action: "write", Target: UnboundConfigFile}
		if _, err := env.System.Files.Stat(ctx, unboundDir); errors.Is(err, system.ErrNotFound) {
			if env.Check {
				return agent.Changed(write), nil
			}
			return agent.Result{}, ErrUnboundMissing.New()
		} else if err != nil {
			return agent.Result{}, err
		}
		f := env.System.Files.Beneath(unboundDir)
		dir := path.Dir(UnboundConfigFile)
		old, had, err := readOptional(ctx, f, UnboundConfigFile, maxConfig)
		if err != nil {
			return agent.Result{}, err
		}
		if had && bytes.Equal(old, content) {
			env.RememberFile(ctx, UnboundConfigFile, content)
			return agent.Unchanged(), nil
		}
		running := unitActive(ctx, env, unboundUnit)
		effects := []system.Effect{write}
		if running {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "restart", Target: unboundUnit})
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		if _, err := f.Stat(ctx, dir); errors.Is(err, system.ErrNotFound) {
			if err := f.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
				return agent.Result{}, err
			}
		}
		if err := f.WriteFile(ctx, UnboundConfigFile, content, 0o644, system.Owner{}); err != nil {
			return agent.Result{}, err
		}
		if out, err := runProgram(ctx, env, unboundCheckPath); err != nil {
			if had {
				_ = f.WriteFile(ctx, UnboundConfigFile, old, 0o644, system.Owner{})
			} else {
				_ = f.Remove(ctx, UnboundConfigFile)
			}
			return agent.Result{}, ErrConfigRefused.New("service", "Unbound", "reason", reason(out, err))
		}
		env.RememberFile(ctx, UnboundConfigFile, content)
		if running {
			if err := env.System.Units.Restart(ctx, unboundUnit); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effects...), nil
	},
})

// RemoveResolverConfig takes Unbound's settings away again.
var RemoveResolverConfig = agent.Register(agent.Def[agent.Empty, agent.Result]{
	Name:        "dns.RemoveResolverConfig",
	Summary:     "Remove the local resolver's settings",
	Description: "Removes the settings Racksail gave Unbound, once the server no longer needs its own resolver.",
	Effects: func(agent.Empty) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: UnboundConfigFile}}
	},
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (agent.Result, error) {
		if _, err := env.System.Files.Stat(ctx, UnboundConfigFile); errors.Is(err, system.ErrNotFound) {
			env.Forget(ctx, UnboundConfigFile)
			return agent.Unchanged(), nil
		} else if err != nil {
			return agent.Result{}, err
		}
		effect := system.Effect{Type: system.EffectFile, Action: "delete", Target: UnboundConfigFile}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if err := env.System.Files.Beneath(unboundDir).Remove(ctx, UnboundConfigFile); err != nil {
			return agent.Result{}, err
		}
		env.Forget(ctx, UnboundConfigFile)
		return agent.Changed(effect), nil
	},
})

// LocalResolverInput says whether the server uses the local resolver.
type LocalResolverInput struct {
	Enable bool `json:"enable" doc:"Point the server at the local resolver, or put back the resolver settings it had before"`
}

// Validate implements agent.Input.
func (LocalResolverInput) Validate() error { return nil }

const savedLink = "symlink:"
const savedMissing = "missing\n"

// UseLocalResolver points the server at the local resolver, or back.
var UseLocalResolver = agent.Register(agent.Def[LocalResolverInput, agent.Result]{
	Name:    "dns.UseLocalResolver",
	Summary: "Point the server at its own resolver",
	Description: "Writes /etc/resolv.conf to ask the local resolver first, keeping what it replaces, its other resolvers as fallbacks included; " +
		"or puts back what it replaced.",
	Effects: func(in LocalResolverInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: ResolvConf}}
	},
	Run: func(ctx context.Context, env *agent.Env, in LocalResolverInput) (agent.Result, error) {
		etc := env.System.Files.Beneath("/etc")
		state := env.System.Files.Beneath(system.AgentStateDir)
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: ResolvConf}
		info, err := etc.Stat(ctx, ResolvConf)
		var current []byte
		link, missing := "", false
		switch {
		case errors.Is(err, system.ErrNotFound):
			missing = true
		case err != nil:
			return agent.Result{}, err
		case info.IsSymlink():
			link = info.Target
		default:
			if current, err = etc.ReadFile(ctx, ResolvConf, 1<<20); err != nil {
				return agent.Result{}, err
			}
		}
		if in.Enable {
			if link == "" && ours(current) {
				return agent.Unchanged(), nil
			}
			if env.Check {
				return agent.Changed(effect), nil
			}
			// The server is never pointed at a resolver that doesn't run.
			if !unitActive(ctx, env, unboundUnit) {
				return agent.Unchanged(), nil
			}
			saved := current
			switch {
			case link != "":
				saved = []byte(savedLink + link + "\n")
				// What a link points at, such as systemd-resolved's stub, gives
				// the fallbacks.
				target := link
				if !path.IsAbs(target) {
					target = path.Join("/etc", link)
				}
				current, _ = env.System.Files.ReadFile(ctx, target, 1<<20)
			case missing:
				saved = []byte(savedMissing)
			}
			if err := ensureDir(ctx, env.System.Files.Beneath(path.Dir(system.AgentStateDir)), system.AgentStateDir); err != nil {
				return agent.Result{}, err
			}
			if err := ensureDir(ctx, state, path.Dir(ResolvConfSaved)); err != nil {
				return agent.Result{}, err
			}
			if err := state.WriteFile(ctx, ResolvConfSaved, saved, 0o600, system.Owner{}); err != nil {
				return agent.Result{}, err
			}
			if link != "" {
				if err := etc.Remove(ctx, ResolvConf); err != nil {
					return agent.Result{}, err
				}
			}
			if err := etc.WriteFile(ctx, ResolvConf, renderResolvConf(current), 0o644, system.Owner{}); err != nil {
				return agent.Result{}, err
			}
			return agent.Changed(effect), nil
		}
		saved, hadSaved, err := readOptional(ctx, state, ResolvConfSaved, 1<<20)
		if err != nil {
			return agent.Result{}, err
		}
		if link != "" || !ours(current) {
			if hadSaved && !env.Check {
				// A copy kept for settings someone has since replaced is stale.
				_ = state.Remove(ctx, ResolvConfSaved)
				_ = state.Remove(ctx, path.Dir(ResolvConfSaved))
			}
			return agent.Unchanged(), nil
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		switch {
		case !hadSaved:
			// Nothing was kept, so the fallbacks become the resolvers.
			var kept []string
			for _, line := range strings.Split(string(current), "\n") {
				if line != "" && !strings.HasPrefix(line, "#") && line != "nameserver 127.0.0.1" {
					kept = append(kept, line)
				}
			}
			err = etc.WriteFile(ctx, ResolvConf, []byte(strings.Join(kept, "\n")+"\n"), 0o644, system.Owner{})
		case bytes.HasPrefix(saved, []byte(savedLink)):
			if err = etc.Remove(ctx, ResolvConf); err == nil {
				err = etc.Symlink(ctx, strings.TrimSpace(strings.TrimPrefix(string(saved), savedLink)), ResolvConf)
			}
		case string(saved) == savedMissing:
			err = etc.Remove(ctx, ResolvConf)
		default:
			err = etc.WriteFile(ctx, ResolvConf, saved, 0o644, system.Owner{})
		}
		if err != nil {
			return agent.Result{}, ErrResolverRestore.New("reason", err.Error())
		}
		_ = state.Remove(ctx, ResolvConfSaved)
		_ = state.Remove(ctx, path.Dir(ResolvConfSaved))
		return agent.Changed(effect), nil
	},
})

// tempName is a file next to p to write before it replaces p, unique so
// two writes of p at once can't mix.
func tempName(p string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return path.Join(path.Dir(p), "."+path.Base(p)+"."+hex.EncodeToString(b[:]))
}

// StopServicesInput names the DNS services to stop.
type StopServicesInput struct {
	Units []string `json:"units" doc:"The units to stop and keep from starting at boot: knot.service, unbound.service or both"`
}

// Validate implements agent.Input.
func (in StopServicesInput) Validate() error {
	for _, u := range in.Units {
		if u != knotUnit && u != unboundUnit {
			return fmt.Errorf("%s isn't a DNS service", u)
		}
	}
	return nil
}

// StopServices stops Knot DNS or Unbound once nothing needs them.
var StopServices = agent.Register(agent.Def[StopServicesInput, agent.Result]{
	Name:    "dns.StopServices",
	Summary: "Stop the DNS services",
	Description: "Stops Knot DNS or the local resolver and keeps them from starting at boot, once the server serves no zone or " +
		"no longer runs its own resolver. Services that aren't installed are left alone.",
	Effects: func(in StopServicesInput) []system.Effect {
		var out []system.Effect
		for _, u := range in.Units {
			out = append(out, system.Effect{Type: system.EffectService, Action: "stop", Target: u})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in StopServicesInput) (agent.Result, error) {
		var effects []system.Effect
		for _, u := range in.Units {
			st, err := env.System.Units.Status(ctx, u)
			if err != nil {
				return agent.Result{}, err
			}
			if st.LoadState == "not-found" {
				continue
			}
			if st.Active() || st.ActiveState == "activating" {
				effects = append(effects, system.Effect{Type: system.EffectService, Action: "stop", Target: u})
				if !env.Check {
					if err := env.System.Units.Stop(ctx, u); err != nil {
						return agent.Result{}, err
					}
				}
			}
			if st.UnitFileState == "enabled" {
				effects = append(effects, system.Effect{Type: system.EffectService, Action: "disable", Target: u})
				if !env.Check {
					if err := env.System.Units.Disable(ctx, u); err != nil {
						return agent.Result{}, err
					}
				}
			}
		}
		if len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		return agent.Changed(effects...), nil
	},
})

// StartServices starts Knot DNS or Unbound again, as turning the module
// back on does for the zones it kept.
var StartServices = agent.Register(agent.Def[StopServicesInput, agent.Result]{
	Name:    "dns.StartServices",
	Summary: "Start the DNS services",
	Description: "Starts Knot DNS or the local resolver and has them start at boot, as when the DNS module is turned on again " +
		"with zones it kept. Services that aren't installed are left alone.",
	Effects: func(in StopServicesInput) []system.Effect {
		var out []system.Effect
		for _, u := range in.Units {
			out = append(out, system.Effect{Type: system.EffectService, Action: "start", Target: u})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in StopServicesInput) (agent.Result, error) {
		var effects []system.Effect
		for _, u := range in.Units {
			st, err := env.System.Units.Status(ctx, u)
			if err != nil {
				return agent.Result{}, err
			}
			if st.LoadState == "not-found" {
				continue
			}
			if st.UnitFileState != "enabled" {
				effects = append(effects, system.Effect{Type: system.EffectService, Action: "enable", Target: u})
				if !env.Check {
					if err := env.System.Units.Enable(ctx, u); err != nil {
						return agent.Result{}, err
					}
				}
			}
			if !st.Active() {
				effects = append(effects, system.Effect{Type: system.EffectService, Action: "start", Target: u})
				if !env.Check {
					if err := env.System.Units.Start(ctx, u); err != nil {
						return agent.Result{}, err
					}
				}
			}
		}
		if len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		return agent.Changed(effects...), nil
	},
})

func ensureDir(ctx context.Context, f system.Files, dir string) error {
	if _, err := f.Stat(ctx, dir); err == nil {
		return nil
	} else if !errors.Is(err, system.ErrNotFound) {
		return err
	}
	return f.Mkdir(ctx, dir, 0o700, system.Owner{})
}

// BackupInput names a zone and the directory its keys are written to or
// read from.
type BackupInput struct {
	Zone string `json:"zone" doc:"The zone's name" example:"example.com"`
	Dir  string `json:"dir" doc:"The directory the backup is in, under /var/lib/racksail, /srv/racksail or /mnt/racksail"`
}

// backupRoots are where zone backups may be written.
var backupRoots = []string{"/var/lib/racksail/", "/srv/racksail/", "/mnt/racksail/"}

// Validate implements agent.Input.
func (in BackupInput) Validate() error {
	if err := (ZoneInput{Zone: in.Zone}).Validate(); err != nil {
		return err
	}
	if !path.IsAbs(in.Dir) || path.Clean(in.Dir) != in.Dir || strings.ContainsRune(in.Dir, 0) {
		return fmt.Errorf("%q isn't a clean absolute path", in.Dir)
	}
	for _, r := range backupRoots {
		if strings.HasPrefix(in.Dir+"/", r) && in.Dir+"/" != r {
			return nil
		}
	}
	return fmt.Errorf("%s isn't somewhere backups are kept", in.Dir)
}

// knotBackupDir is the directory of one zone's backup, inside one Knot DNS
// may write to.
func knotBackupDir(dir, zone string) (parent, backup string) {
	parent = path.Join(dir, "knot")
	return parent, path.Join(parent, zone)
}

// backupFiles is the view a zone's backup is reached through: the backup
// root that holds dir, below which no symbolic link is followed, so a link
// planted where a backup goes can't send what the agent does as root
// anywhere else. knotc is handed the backup's path and would follow a
// link, so the directories on the way to it can't be links either.
func backupFiles(ctx context.Context, env *agent.Env, in BackupInput) (system.Files, error) {
	root := ""
	for _, r := range backupRoots {
		if strings.HasPrefix(in.Dir+"/", r) {
			root = strings.TrimSuffix(r, "/")
		}
	}
	if root == "" {
		return nil, fmt.Errorf("%s isn't somewhere backups are kept: %w", in.Dir, system.ErrInvalid)
	}
	files := env.System.Files.Beneath(root)
	parent, backup := knotBackupDir(in.Dir, in.Zone)
	for _, p := range []string{in.Dir, parent, backup} {
		info, err := files.Stat(ctx, p)
		switch {
		case errors.Is(err, system.ErrNotFound):
			if p == in.Dir {
				return nil, fmt.Errorf("the backup directory %s: %w", in.Dir, fs.ErrNotExist)
			}
		case err != nil:
			return nil, err
		case info.IsSymlink():
			return nil, fmt.Errorf("%s is a symbolic link, which isn't followed here: %w", p, system.ErrInvalid)
		case !info.IsDir():
			return nil, fmt.Errorf("%s isn't a directory: %w", p, system.ErrInvalid)
		}
	}
	return files, nil
}

// BackupZone writes a zone's DNSSEC keys to a backup.
var BackupZone = agent.Register(agent.Def[BackupInput, agent.Result]{
	Name:    "dns.BackupZone",
	Summary: "Back up a zone's DNSSEC keys",
	Description: "Has Knot DNS write a zone's signing keys and their timing into a backup directory, so a restore keeps the DS record the " +
		"parent zone has. The records themselves are settings, which the panel's own backup holds.",
	Effects: func(in BackupInput) []system.Effect {
		_, b := knotBackupDir(in.Dir, in.Zone)
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: b}}
	},
	Run: func(ctx context.Context, env *agent.Env, in BackupInput) (agent.Result, error) {
		parent, backup := knotBackupDir(in.Dir, in.Zone)
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: backup}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if !unitActive(ctx, env, knotUnit) {
			return agent.Result{}, ErrKnotStopped.New("what", "back up the keys of "+in.Zone)
		}
		f, err := backupFiles(ctx, env, in)
		if err != nil {
			return agent.Result{}, err
		}
		if _, err := f.Stat(ctx, parent); errors.Is(err, system.ErrNotFound) {
			if err := f.Mkdir(ctx, parent, 0o700, system.Owner{User: "knot", Group: "knot"}); err != nil {
				return agent.Result{}, err
			}
		}
		if err := f.RemoveAll(ctx, backup); err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		if out, err := runProgram(ctx, env, knotcPath, "-b", "zone-backup", in.Zone, "+backupdir", backup,
			"+kaspdb", "+nozonefile", "+nojournal", "+notimers", "+nocatalog"); err != nil {
			return agent.Result{}, ErrKnotFailed.New("what", "back up the keys of "+in.Zone, "reason", reason(out, err))
		}
		return agent.Changed(effect), nil
	},
})

// RestoreZone loads a zone's DNSSEC keys back from a backup.
var RestoreZone = agent.Register(agent.Def[BackupInput, agent.Result]{
	Name:    "dns.RestoreZone",
	Summary: "Restore a zone's DNSSEC keys",
	Description: "Has Knot DNS load a zone's signing keys back from a backup BackupZone wrote, so the zone is signed with the keys " +
		"its parent's DS record names.",
	Effects: func(in BackupInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "restore", Target: knotUnit, Detail: in.Zone}}
	},
	Run: func(ctx context.Context, env *agent.Env, in BackupInput) (agent.Result, error) {
		_, backup := knotBackupDir(in.Dir, in.Zone)
		effect := system.Effect{Type: system.EffectService, Action: "restore", Target: knotUnit, Detail: in.Zone}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if !unitActive(ctx, env, knotUnit) {
			return agent.Result{}, ErrKnotStopped.New("what", "restore the keys of "+in.Zone)
		}
		if _, err := backupFiles(ctx, env, in); err != nil {
			return agent.Result{}, err
		}
		if out, err := runProgram(ctx, env, knotcPath, "-b", "zone-restore", in.Zone, "+backupdir", backup,
			"+kaspdb", "+nozonefile", "+nojournal", "+notimers", "+nocatalog"); err != nil {
			return agent.Result{}, ErrKnotFailed.New("what", "restore the keys of "+in.Zone, "reason", reason(out, err))
		}
		return agent.Changed(effect), nil
	},
})

// StatsOutput is Knot DNS's counters.
type StatsOutput struct {
	Running bool               `json:"running" doc:"Whether Knot DNS runs"`
	Values  map[string]float64 `json:"values,omitempty" doc:"Its counters, by name as knotc stats writes them"`
}

// Stats reads Knot DNS's counters.
var Stats = agent.Register(agent.Def[agent.Empty, StatsOutput]{
	Name:        "dns.Stats",
	Summary:     "Read Knot DNS's counters",
	Description: "Reads the counters knotc stats reports: the zones Knot DNS serves and the queries it answered, by protocol and kind.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (StatsOutput, error) {
		var out StatsOutput
		if !unitActive(ctx, env, knotUnit) {
			return out, nil
		}
		out.Running = true
		res, err := runProgram(ctx, env, knotcPath, "stats")
		if err != nil {
			return out, ErrKnotFailed.New("what", "report its counters", "reason", reason(res, err))
		}
		out.Values = parseStats(string(res.Stdout))
		return out, nil
	},
})

// parseStats reads knotc stats, lines such as server.zone-count = 2 and
// mod-stats.request-protocol[udp4] = 10.
func parseStats(text string) map[string]float64 {
	out := map[string]float64{}
	for _, line := range strings.Split(text, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			continue
		}
		out[strings.TrimSpace(k)] = n
	}
	return out
}
