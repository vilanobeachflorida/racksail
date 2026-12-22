package mail

import (
	"context"
	"fmt"
	"io/fs"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// Debian builds Cyrus without libcap, so its master stays root until it
// has bound its services: it reads imapd.conf, writes its PID file, runs
// what cyrus.conf's START names and removes and binds its services'
// sockets as root, then becomes the user imapd.conf names. So imapd.conf
// and cyrus.conf take no raw file: the agent writes them itself, from
// settings and entries render.CheckIMAPD and render.CheckCyrus have found
// to decide nothing about what runs as root, as ConfigurePostfix writes
// Postfix's.

// cyrusUnit runs Cyrus's master.
const cyrusUnit = "cyrus-imapd.service"

// cyrusEtc is where Cyrus reads its configuration.
const cyrusEtc = "/etc"

// cyrusPassword is a password Cyrus signs in to Postfix with, as the
// module makes them.
var cyrusPassword = lazyregexp.New(`^[!-~]{1,256}$`)

// CyrusEntry is an entry of cyrus.conf.
type CyrusEntry struct {
	Cmd     string            `json:"cmd" doc:"The Cyrus program the entry runs and its arguments, such as imapd -s"`
	Options map[string]string `json:"options,omitempty" doc:"The entry's other settings, such as listen, prefork or period"`
}

// CyrusInput is Cyrus IMAP's configuration as the mail module renders it.
type CyrusInput struct {
	Settings map[string]string     `json:"settings" doc:"imapd.conf's settings by name, none of which decides as whom Cyrus runs or names a program it runs"`
	Start    map[string]CyrusEntry `json:"start,omitempty" doc:"What Cyrus's master runs as root as it starts, which only recovers Cyrus's databases"`
	Services map[string]CyrusEntry `json:"services" doc:"The services Cyrus's master runs, by name, each listening on the network or on a socket in the mail module's spool"`
	Events   map[string]CyrusEntry `json:"events,omitempty" doc:"What Cyrus's master runs from time to time, by name"`
	Daemon   map[string]CyrusEntry `json:"daemon,omitempty" doc:"The daemons Cyrus's master keeps running, by name"`
	// The passwords Cyrus signs in to Postfix's port for it with, which
	// the agent adds to imapd.conf once it has checked the rest.
	SievePassword string `json:"sievePassword" doc:"The password Cyrus sends its mailboxes' mail with"`
	JMAPPassword  string `json:"jmapPassword" doc:"The password Cyrus sends what mail apps submit over JMAP with"`
	// CertificateUntil is when the certificate the settings name ends. A
	// renewed one is installed in the same files, so its end is all that
	// changes here.
	CertificateUntil time.Time `json:"certificateUntil,omitzero" doc:"When the certificate the settings name ends, which imapd.conf says in a comment, so that Cyrus is told of a renewed one"`
}

// Validate implements agent.Input.
func (in CyrusInput) Validate() error {
	if len(in.Settings) == 0 || len(in.Settings) > 1000 {
		return fmt.Errorf("imapd.conf needs between 1 and 1000 settings: %w", system.ErrInvalid)
	}
	if len(in.Services) == 0 || len(in.Start)+len(in.Services)+len(in.Events)+len(in.Daemon) > 500 {
		return fmt.Errorf("cyrus.conf needs between 1 and 500 entries, services among them: %w", system.ErrInvalid)
	}
	for what, p := range map[string]string{"the Sieve sender's password": in.SievePassword, "the JMAP sender's password": in.JMAPPassword} {
		if !cyrusPassword.MatchString(p) {
			return fmt.Errorf("%s must be 1 to 256 characters with no spaces: %w", what, system.ErrInvalid)
		}
	}
	if err := render.CheckIMAPD(render.IMAPDOf(in.Settings)); err != nil {
		return fmt.Errorf("imapd.conf: %w: %w", err, system.ErrInvalid)
	}
	if err := render.CheckCyrus(in.cyrus()); err != nil {
		return fmt.Errorf("cyrus.conf: %w: %w", err, system.ErrInvalid)
	}
	return nil
}

// cyrus is the document of cyrus.conf's entries.
func (in CyrusInput) cyrus() render.Patched {
	sections := map[string]map[string]render.CyrusEntry{}
	for section, entries := range map[string]map[string]CyrusEntry{"start": in.Start, "services": in.Services, "events": in.Events, "daemon": in.Daemon} {
		sections[section] = map[string]render.CyrusEntry{}
		for name, e := range entries {
			sections[section][name] = render.CyrusEntry{Cmd: e.Cmd, Options: e.Options}
		}
	}
	return render.CyrusOf(sections)
}

// cyrusInput is the operation's input for Cyrus's documents as the hooks
// of their points left them.
func cyrusInput(imapd, cyrusDoc render.Patched, sievePassword, jmapPassword string) CyrusInput {
	in := CyrusInput{Settings: render.IMAPDSettings(imapd), SievePassword: sievePassword, JMAPPassword: jmapPassword}
	entries := render.CyrusEntries(cyrusDoc)
	convert := func(section string) map[string]CyrusEntry {
		if len(entries[section]) == 0 {
			return nil
		}
		out := map[string]CyrusEntry{}
		for name, e := range entries[section] {
			out[name] = CyrusEntry{Cmd: e.Cmd, Options: e.Options}
		}
		return out
	}
	in.Start, in.Services, in.Events, in.Daemon = convert("start"), convert("services"), convert("events"), convert("daemon")
	return in
}

// cyrusFile is a file the agent writes for Cyrus, root's alone to change.
type cyrusFile struct {
	path    string
	content []byte
	perm    fs.FileMode
	group   string
}

// files are Cyrus's files as the operation writes them: imapd.conf, which
// holds the passwords Cyrus signs in with, for root and the mail group
// alone, and cyrus.conf.
func (in CyrusInput) files() []cyrusFile {
	imapd := render.WriteIMAPD(render.WithCyrusSenders(render.IMAPDOf(in.Settings), in.SievePassword, in.JMAPPassword))
	if !in.CertificateUntil.IsZero() {
		imapd = append(imapd, "# The certificate ends on "+in.CertificateUntil.UTC().Format(time.DateTime)+" UTC.\n"...)
	}
	return []cyrusFile{
		{render.IMAPDConf, imapd, 0o640, mailGroup},
		{render.CyrusConf, render.WriteCyrus(in.cyrus()), 0o644, "root"},
	}
}

// ConfigureCyrus writes Cyrus's configuration and has it read it.
var ConfigureCyrus = agent.Register(agent.Def[CyrusInput, agent.Result]{
	Name:    "mail.ConfigureCyrus",
	Summary: "Configure Cyrus IMAP",
	Description: "Writes Cyrus's imapd.conf and cyrus.conf from the settings and entries given, adding the passwords Cyrus sends mail with, " +
		"then restarts Cyrus when it runs and cyrus.conf changed, since its master binds its services only as it starts, " +
		"or has it recycle its services when only imapd.conf did. No setting may decide as whom Cyrus runs or name a program it runs, " +
		"every entry runs one of Cyrus's own programs, START only recovers Cyrus's databases, and services listen on the network or " +
		"on a socket in the mail module's spool. Nothing happens when both files are as they would be written.",
	Sensitive: true,
	Effects: func(in CyrusInput) []system.Effect {
		var out []system.Effect
		for _, f := range in.files() {
			out = append(out, system.Effect{Type: system.EffectFile, Action: "write", Target: f.path, DiskBytes: int64(len(f.content))})
		}
		return append(out, system.Effect{Type: system.EffectService, Action: "restart", Target: cyrusUnit})
	},
	Run: func(ctx context.Context, env *agent.Env, in CyrusInput) (agent.Result, error) {
		files := env.System.Files.Beneath(cyrusEtc)
		var res agent.Result
		services := false
		for _, f := range in.files() {
			same, err := writtenWith(ctx, files, f.path, f.content, f.perm, f.group)
			if err != nil {
				return agent.Result{}, err
			}
			if same {
				env.RememberFile(ctx, f.path, f.content)
				continue
			}
			if !env.Check {
				if err := files.WriteFile(ctx, f.path, f.content, f.perm, system.Owner{Group: f.group}); err != nil {
					return agent.Result{}, err
				}
				env.RememberFile(ctx, f.path, f.content)
			}
			res.Changed = true
			res.Effects = append(res.Effects, system.Effect{Type: system.EffectFile, Action: "write", Target: f.path, DiskBytes: int64(len(f.content))})
			services = services || f.path == render.CyrusConf
		}
		if !res.Changed {
			return res, nil
		}
		st, err := env.System.Units.Status(ctx, cyrusUnit)
		if err != nil || !st.Active() {
			return res, nil
		}
		// A SIGHUP has the master pass it on to its services, which end
		// once idle and start again reading imapd.conf. Services it would
		// bind anew need root, which the master gave up once it started,
		// and Debian's unit has no reload.
		if env.Check {
			effect := system.Effect{Type: system.EffectService, Action: "restart", Target: cyrusUnit}
			if !services {
				effect = system.Effect{Type: system.EffectProcess, Action: "signal", Target: cyrusUnit, Detail: string(system.SIGHUP)}
			}
			res.Effects = append(res.Effects, effect)
			return res, nil
		}
		var r agent.Result
		if services {
			r, err = invoke[agent.Result](ctx, env, agent.RestartUnit, agent.UnitInput{Name: cyrusUnit})
		} else {
			r, err = invoke[agent.Result](ctx, env, agent.KillUnit, agent.KillUnitInput{Name: cyrusUnit, Signal: system.SIGHUP})
		}
		if err != nil {
			return res, err
		}
		res.Effects = append(res.Effects, r.Effects...)
		return res, nil
	},
})
