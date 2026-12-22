package mail

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// Postfix's master runs as root and starts what master.cf names, from the
// directories main.cf names, and postfix(1) runs postfix-script from there
// as root too. So /etc/postfix takes no raw file: the agent writes
// Postfix's files itself, from settings render.CheckMain and
// render.CheckMaster have found to decide nothing about what runs as root,
// and only once the files pass render.CheckPostfixFile as Postfix reads
// them, as shares.ApplySamba takes only the smb.conf the shares module
// writes.

// postfixUnit is the unit that reloads Postfix's configuration.
const postfixUnit = "postfix.service"

// maxConfigRead bounds a file the operations that write Postfix's and
// Cyrus's configuration read back to compare.
const maxConfigRead = 4 << 20

// PostfixService is a line of master.cf.
type PostfixService struct {
	Private string            `json:"private" doc:"Whether only Postfix reaches the service: y, n, or - for Postfix's default"`
	Unpriv  string            `json:"unpriv" doc:"Whether the service drops root's privileges: y, n, or - for Postfix's default; only local and virtual keep them"`
	Chroot  string            `json:"chroot" doc:"Whether the service runs chrooted: y, n, or - for Postfix's default"`
	Wakeup  string            `json:"wakeup" doc:"How often master wakes the service, in seconds, or - for never"`
	MaxProc string            `json:"maxproc" doc:"How many processes the service runs at most, or - for Postfix's default"`
	Command string            `json:"command" doc:"The Postfix daemon the service runs, such as smtpd, with -v alone after it"`
	Options map[string]string `json:"options,omitempty" doc:"The main.cf settings the service overrides, as master.cf's -o options"`
}

// PostfixInput is Postfix's configuration as the mail module renders it.
type PostfixInput struct {
	Main     map[string]string         `json:"main" doc:"main.cf's settings by name, none of which decides what runs as root or as whom"`
	Services map[string]PostfixService `json:"services" doc:"master.cf's services by name and type, such as smtp/inet, each running one of Postfix's own daemons"`
	// OwnAddresses are refused on port 25, besides loopback: what runs
	// here reaches the server's addresses.
	OwnAddresses []string `json:"ownAddresses,omitempty" maxItems:"4096" doc:"The server's addresses, which port 25 refuses mail from as it does loopback's"`
}

// Validate implements agent.Input.
func (in PostfixInput) Validate() error {
	if len(in.Main) == 0 || len(in.Main) > 1000 {
		return fmt.Errorf("main.cf needs between 1 and 1000 settings: %w", system.ErrInvalid)
	}
	if len(in.Services) == 0 || len(in.Services) > 500 {
		return fmt.Errorf("master.cf needs between 1 and 500 services: %w", system.ErrInvalid)
	}
	if len(in.OwnAddresses) > 4096 {
		return fmt.Errorf("give at most 4096 of the server's addresses: %w", system.ErrInvalid)
	}
	for _, a := range in.OwnAddresses {
		if ip, err := netip.ParseAddr(a); err != nil || ip.Zone() != "" {
			return fmt.Errorf("%q isn't an address: %w", a, system.ErrInvalid)
		}
	}
	if err := render.CheckMain(in.main()); err != nil {
		return fmt.Errorf("main.cf: %w: %w", err, system.ErrInvalid)
	}
	if err := render.CheckMaster(in.master()); err != nil {
		return fmt.Errorf("master.cf: %w: %w", err, system.ErrInvalid)
	}
	for _, f := range in.files() {
		if name, ok := strings.CutPrefix(f.path, render.PostfixDir+"/"); ok {
			if err := render.CheckPostfixFile(name, f.content); err != nil {
				return fmt.Errorf("%w: %w", err, system.ErrInvalid)
			}
		}
	}
	return nil
}

func (in PostfixInput) main() render.Patched { return render.MainOf(in.Main) }

func (in PostfixInput) master() render.Patched {
	services := make(map[string]render.MasterService, len(in.Services))
	for name, s := range in.Services {
		services[name] = render.MasterService{
			Private: s.Private, Unpriv: s.Unpriv, Chroot: s.Chroot, Wakeup: s.Wakeup, MaxProc: s.MaxProc, Command: s.Command, Options: s.Options,
		}
	}
	return render.MasterOf(services)
}

// postfixInput is the operation's input for Postfix's documents as the
// hooks of their points left them. Addresses with a zone, which the table
// can't hold, are left out.
func postfixInput(mainDoc, masterDoc render.Patched, own []string) PostfixInput {
	in := PostfixInput{Main: render.MainSettings(mainDoc), Services: map[string]PostfixService{}}
	for _, a := range own {
		if ip, err := netip.ParseAddr(a); err == nil && ip.Zone() == "" {
			in.OwnAddresses = append(in.OwnAddresses, a)
		}
	}
	for name, s := range render.MasterServices(masterDoc) {
		in.Services[name] = PostfixService{
			Private: s.Private, Unpriv: s.Unpriv, Chroot: s.Chroot, Wakeup: s.Wakeup, MaxProc: s.MaxProc, Command: s.Command, Options: s.Options,
		}
	}
	return in
}

// postfixFile is a file the agent writes for Postfix, root's alone to
// change.
type postfixFile struct {
	path    string
	content []byte
}

// files are Postfix's files as the operation writes them: main.cf and
// master.cf, the table of the server's own addresses, the sendmail
// command's header checks, and Cyrus SASL's settings for each port that
// signs in.
func (in PostfixInput) files() []postfixFile {
	return []postfixFile{
		{render.PostfixDir + "/main.cf", render.WriteMain(in.main())},
		{render.PostfixDir + "/master.cf", render.WriteMaster(in.master())},
		{render.OwnAddressesTable, render.OwnAddressesRefused(in.OwnAddresses)},
		{render.LocalHeaderChecks, render.LocalHeaderChecksFile()},
		{render.SASLDir + "/smtpd.conf", render.SASLConfig()},
		{render.SASLDir + "/" + render.LocalSASLName + ".conf", render.LocalSASLConfig()},
		{render.SASLDir + "/" + render.CyrusSASLName + ".conf", render.CyrusSASLConfig()},
		{render.SASLDir + "/" + render.SitesSASLName + ".conf", render.SitesSASLConfig()},
	}
}

// postfixOwnFiles are the files Racksail adds to those Postfix's package
// ships, which purging it leaves.
var postfixOwnFiles = []string{render.SASLDir, render.OwnAddressesTable, render.LocalHeaderChecks}

// postfixFiles are every file ConfigurePostfix writes.
var postfixFiles = []string{
	render.PostfixDir + "/main.cf", render.PostfixDir + "/master.cf", render.OwnAddressesTable, render.LocalHeaderChecks,
	render.SASLDir + "/smtpd.conf", render.SASLDir + "/" + render.LocalSASLName + ".conf", render.SASLDir + "/" + render.CyrusSASLName + ".conf",
	render.SASLDir + "/" + render.SitesSASLName + ".conf",
}

// ConfigurePostfix writes Postfix's configuration and has it reload.
var ConfigurePostfix = agent.Register(agent.Def[PostfixInput, agent.Result]{
	Name:    "mail.ConfigurePostfix",
	Summary: "Configure Postfix",
	Description: "Writes Postfix's main.cf and master.cf from the settings and services given, with the table of the server's own " +
		"addresses, the sendmail command's header checks and Cyrus SASL's settings, then has Postfix reload when any changed and it runs. " +
		"No setting may decide what runs as root or as whom, such as daemon_directory, and every service runs one of Postfix's own " +
		"daemons. Nothing happens when every file is as it would be written.",
	Effects: func(in PostfixInput) []system.Effect {
		var out []system.Effect
		for _, f := range in.files() {
			out = append(out, system.Effect{Type: system.EffectFile, Action: "write", Target: f.path, DiskBytes: int64(len(f.content))})
		}
		return append(out, system.Effect{Type: system.EffectService, Action: "reload", Target: postfixUnit})
	},
	Run: func(ctx context.Context, env *agent.Env, in PostfixInput) (agent.Result, error) {
		if !env.Check {
			if err := ensureRootDir(ctx, env.System.Files, render.PostfixDir); err != nil {
				return agent.Result{}, err
			}
		}
		files := env.System.Files.Beneath(render.PostfixDir)
		if !env.Check {
			if err := ensureRootDir(ctx, files, render.SASLDir); err != nil {
				return agent.Result{}, err
			}
		}
		var res agent.Result
		for _, f := range in.files() {
			same, err := writtenAs(ctx, files, f)
			if err != nil {
				return agent.Result{}, err
			}
			if same {
				env.RememberFile(ctx, f.path, f.content)
				continue
			}
			if !env.Check {
				if err := files.WriteFile(ctx, f.path, f.content, 0o644, system.Owner{}); err != nil {
					return agent.Result{}, err
				}
				env.RememberFile(ctx, f.path, f.content)
			}
			res.Changed = true
			res.Effects = append(res.Effects, system.Effect{Type: system.EffectFile, Action: "write", Target: f.path, DiskBytes: int64(len(f.content))})
		}
		if !res.Changed {
			return res, nil
		}
		st, err := env.System.Units.Status(ctx, postfixUnit)
		if err != nil || !st.Active() {
			return res, nil
		}
		if env.Check {
			res.Effects = append(res.Effects, system.Effect{Type: system.EffectService, Action: "reload", Target: postfixUnit})
			return res, nil
		}
		r, err := invoke[agent.Result](ctx, env, agent.ReloadUnit, agent.UnitInput{Name: postfixUnit})
		if err != nil {
			return res, err
		}
		res.Effects = append(res.Effects, r.Effects...)
		return res, nil
	},
})

// RemovePostfixFiles takes away the files Racksail adds to Postfix's own.
var RemovePostfixFiles = agent.Register(agent.Def[NoInput, agent.Result]{
	Name:    "mail.RemovePostfixFiles",
	Summary: "Remove Racksail's Postfix files",
	Description: "Removes the files Racksail adds to those Postfix's package ships, which purging the package leaves: Cyrus SASL's " +
		"settings, the table of the server's own addresses and the sendmail command's header checks. None of the files " +
		"ConfigurePostfix wrote is checked for changes afterwards.",
	Effects: func(NoInput) []system.Effect {
		out := make([]system.Effect, 0, len(postfixOwnFiles))
		for _, p := range postfixOwnFiles {
			out = append(out, system.Effect{Type: system.EffectFile, Action: "remove", Target: p})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, _ NoInput) (agent.Result, error) {
		var res agent.Result
		if _, err := env.System.Files.Stat(ctx, render.PostfixDir); missing(err) {
			env.Forget(ctx, postfixFiles...)
			return res, nil
		} else if err != nil {
			return res, err
		}
		files := env.System.Files.Beneath(render.PostfixDir)
		for _, p := range postfixOwnFiles {
			if _, err := files.Stat(ctx, p); missing(err) {
				continue
			} else if err != nil {
				return res, err
			}
			if !env.Check {
				if err := files.RemoveAll(ctx, p); err != nil {
					return res, err
				}
			}
			res.Changed = true
			res.Effects = append(res.Effects, system.Effect{Type: system.EffectFile, Action: "remove", Target: p})
		}
		// None of what ConfigurePostfix wrote is Racksail's to put back any
		// more: main.cf and master.cf stay for purging Postfix's package.
		env.Forget(ctx, postfixFiles...)
		return res, nil
	},
})

// NoInput takes nothing.
type NoInput struct{}

// Validate implements agent.Input.
func (NoInput) Validate() error { return nil }

// writtenAs reports whether a file is already as the operation writes it:
// the same contents, root's, readable by all and written by root alone.
func writtenAs(ctx context.Context, files system.Files, f postfixFile) (bool, error) {
	return writtenWith(ctx, files, f.path, f.content, 0o644, "root")
}

// writtenWith reports whether a file is already as an operation writes
// it: the same contents, owned by root and the group given, with the
// permissions given.
func writtenWith(ctx context.Context, files system.Files, p string, content []byte, perm fs.FileMode, group string) (bool, error) {
	info, err := files.Stat(ctx, p)
	switch {
	case missing(err):
		return false, nil
	case err != nil:
		return false, err
	case info.IsDir():
		return false, fmt.Errorf("%s is a directory: %w", p, system.ErrExists)
	case info.IsSymlink() || info.Perm() != perm || info.Owner != "root" || info.Group != group:
		return false, nil
	}
	current, err := files.ReadFile(ctx, p, maxConfigRead)
	if errors.Is(err, system.ErrTooLarge) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return bytes.Equal(current, content), nil
}

// ensureRootDir makes a directory of root's that all may read, unless it
// is there.
func ensureRootDir(ctx context.Context, files system.Files, dir string) error {
	err := files.Mkdir(ctx, dir, 0o755, system.Owner{})
	if err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

// missing reports whether an error says a path isn't there.
func missing(err error) bool {
	return errors.Is(err, system.ErrNotFound) || errors.Is(err, fs.ErrNotExist)
}
