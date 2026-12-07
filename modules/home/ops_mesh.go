package home

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func init() {
	agent.AllowWrite(headscaleState)
	agent.AllowUnit(headscaleUnit)
	// The agent runs the Headscale CLI as root, so only InstallHeadscale
	// puts anything where it runs from.
	agent.Guard(modules.RuntimeDir(headscaleUpstream, ""))
}

// headscaleEffects are what installing the release does.
func headscaleEffects(f headscaleFile) []system.Effect {
	dir := modules.RuntimeDir(headscaleUpstream, headscaleRelease.Version)
	return []system.Effect{
		{Type: system.EffectDownload, Action: "download", Target: "Headscale " + headscaleRelease.Version, Source: f.URL, DownloadBytes: f.Size},
		{Type: system.EffectFile, Action: "unpack", Target: dir, DiskBytes: f.Size},
	}
}

// InstallHeadscale installs the Headscale release Racksail pins.
var InstallHeadscale = agent.Register(agent.Def[NoInput, agent.Result]{
	Name:    "home.InstallHeadscale",
	Summary: "Install Headscale",
	Description: "Downloads the Headscale release Racksail pins for this machine's architecture from the project's GitHub releases, checks it against the SHA-256 the project published, " +
		"pinned in Racksail, keeps it in a directory of its release under /opt/racksail/runtimes/headscale and removes older releases.",
	Effects: func(NoInput) []system.Effect { return headscaleEffects(headscaleRelease.Files["amd64"]) },
	Run: func(ctx context.Context, env *agent.Env, _ NoInput) (agent.Result, error) {
		facts, err := env.System.Facts.Facts(ctx)
		if err != nil {
			return agent.Result{}, err
		}
		f, ok := headscaleRelease.Files[facts.Arch]
		if !ok {
			return agent.Result{}, fmt.Errorf("headscale has no build for %s servers: %w", facts.Arch, system.ErrInvalid)
		}
		files := env.System.Files
		dir := modules.RuntimeDir(headscaleUpstream, headscaleRelease.Version)
		var effects []system.Effect
		if _, err := files.Stat(ctx, dir); errors.Is(err, system.ErrNotFound) {
			effects = headscaleEffects(f)
		} else if err != nil {
			return agent.Result{}, err
		}
		var older []string
		if entries, err := files.ReadDir(ctx, modules.RuntimeDir(headscaleUpstream, "")); err == nil {
			for _, e := range entries {
				if e.Path != dir {
					older = append(older, e.Path)
					effects = append(effects, system.Effect{Type: system.EffectFile, Action: "remove", Target: e.Path})
				}
			}
		}
		bin := headscaleBinary()
		if info, err := files.Stat(ctx, bin); err == nil && info.Perm() != 0o755 {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "chmod", Target: bin, Detail: "0755"})
		}
		if env.Check || len(effects) == 0 {
			return result(effects), nil
		}
		if _, err := files.Stat(ctx, dir); errors.Is(err, system.ErrNotFound) {
			err := env.System.Packages.InstallArchive(ctx, system.Archive{
				URL: f.URL, SHA256: f.SHA256, Size: f.Size, Format: system.FormatFile, File: "headscale", Dest: dir,
			})
			if err != nil {
				return agent.Result{}, err
			}
		}
		// A release is one file, which comes without its mode.
		if info, err := files.Stat(ctx, bin); err == nil && info.Perm() != 0o755 {
			if err := files.Chmod(ctx, bin, 0o755); err != nil {
				return agent.Result{}, err
			}
		}
		for _, p := range older {
			if err := files.RemoveAll(ctx, p); err != nil {
				return agent.Result{}, err
			}
		}
		return result(effects), nil
	},
})

// HeadscaleInput is Headscale's configuration.
type HeadscaleInput struct {
	Config HeadscaleConfig `json:"config" doc:"What Racksail sets of Headscale's configuration"`
}

// Validate implements agent.Input.
func (in HeadscaleInput) Validate() error { return in.Config.Check() }

// ConfigureHeadscale writes Headscale's configuration and restarts it
// when that changed.
var ConfigureHeadscale = agent.Register(agent.Def[HeadscaleInput, agent.Result]{
	Name:    "home.ConfigureHeadscale",
	Summary: "Configure Headscale",
	Description: "Renders Headscale's config.yaml into " + headscaleConfDir + ", readable by root and Headscale's user, makes its state directory " + headscaleState +
		" and restarts Headscale when it runs and its configuration changed.",
	Effects: func(HeadscaleInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: headscaleConfig}}
	},
	Run: func(ctx context.Context, env *agent.Env, in HeadscaleInput) (agent.Result, error) {
		files := env.System.Files
		data, err := in.Config.Render()
		if err != nil {
			return agent.Result{}, err
		}
		owner := system.Owner{User: headscaleUser, Group: headscaleUser}
		conf := fileWrite{path: headscaleConfig, data: data, mode: 0o640, owner: system.Owner{Group: headscaleUser}}
		var effects []system.Effect
		for _, d := range []struct {
			dir   string
			owner system.Owner
		}{{headscaleConfDir, system.Owner{Group: headscaleUser}}, {headscaleState, owner}} {
			if pending, err := dirPending(ctx, files, d.dir, 0o750, d.owner); err != nil {
				return agent.Result{}, err
			} else if pending {
				effects = append(effects, system.Effect{Type: system.EffectFile, Action: "create", Target: d.dir})
			}
		}
		changed, err := conf.pending(ctx, files)
		if err != nil {
			return agent.Result{}, err
		}
		if changed {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: headscaleConfig})
		}
		active, _, err := unitActive(ctx, env.System.Units, headscaleUnit)
		if err != nil {
			return agent.Result{}, err
		}
		if active && changed {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "restart", Target: headscaleUnit})
		}
		if env.Check || len(effects) == 0 {
			return result(effects), nil
		}
		if err := ensureDir(ctx, files, "/etc/racksail", headscaleConfDir, 0o750, system.Owner{Group: headscaleUser}); err != nil {
			return agent.Result{}, err
		}
		if err := ensureDir(ctx, files, "/var/lib", headscaleState, 0o750, owner); err != nil {
			return agent.Result{}, err
		}
		if changed {
			if err := conf.write(ctx, files); err != nil {
				return agent.Result{}, err
			}
		}
		if active && changed {
			if err := env.System.Units.Restart(ctx, headscaleUnit); err != nil {
				return agent.Result{}, err
			}
		}
		return result(effects), nil
	},
})

// RemoveHeadscaleData removes Headscale's configuration and, with its
// users and devices, its state.
var RemoveHeadscaleData = agent.Register(agent.Def[NoInput, agent.Result]{
	Name:        "home.RemoveHeadscaleData",
	Summary:     "Remove Headscale's configuration and state",
	Description: "Removes " + headscaleConfDir + " and " + headscaleState + ", which holds Headscale's database of users and devices and its keys, once Headscale is stopped.",
	Effects: func(NoInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "delete", Target: headscaleState, Detail: "Headscale's users and devices", Destructive: true}}
	},
	Run: func(ctx context.Context, env *agent.Env, _ NoInput) (agent.Result, error) {
		files := env.System.Files
		var effects []system.Effect
		for _, p := range []string{headscaleConfDir, headscaleState} {
			if _, err := files.Stat(ctx, p); err == nil {
				effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "delete", Target: p, Destructive: p == headscaleState})
			} else if !errors.Is(err, system.ErrNotFound) {
				return agent.Result{}, err
			}
		}
		if env.Check || len(effects) == 0 {
			return result(effects), nil
		}
		for _, p := range []string{headscaleConfDir, headscaleState} {
			if _, err := removeIfThere(ctx, files, p); err != nil {
				return agent.Result{}, err
			}
		}
		return result(effects), nil
	},
})

// The JSON Headscale's command prints with -o json: its gRPC messages as
// Go writes them, with timestamps as seconds and nanoseconds.
type hsTime struct {
	Seconds int64 `json:"seconds"`
	Nanos   int32 `json:"nanos"`
}

func (t *hsTime) time() time.Time {
	if t == nil || t.Seconds <= 0 {
		return time.Time{}
	}
	return time.Unix(t.Seconds, int64(t.Nanos)).UTC()
}

type hsUser struct {
	ID          uint64  `json:"id"`
	Name        string  `json:"name"`
	DisplayName string  `json:"display_name"`
	Email       string  `json:"email"`
	CreatedAt   *hsTime `json:"created_at"`
}

type hsKey struct {
	User       *hsUser  `json:"user"`
	ID         uint64   `json:"id"`
	Key        string   `json:"key"`
	Reusable   bool     `json:"reusable"`
	Ephemeral  bool     `json:"ephemeral"`
	Used       bool     `json:"used"`
	Expiration *hsTime  `json:"expiration"`
	CreatedAt  *hsTime  `json:"created_at"`
	ACLTags    []string `json:"acl_tags"`
}

type hsNode struct {
	ID              uint64   `json:"id"`
	IPAddresses     []string `json:"ip_addresses"`
	Name            string   `json:"name"`
	GivenName       string   `json:"given_name"`
	User            *hsUser  `json:"user"`
	LastSeen        *hsTime  `json:"last_seen"`
	Expiry          *hsTime  `json:"expiry"`
	CreatedAt       *hsTime  `json:"created_at"`
	Online          bool     `json:"online"`
	ApprovedRoutes  []string `json:"approved_routes"`
	AvailableRoutes []string `json:"available_routes"`
	Tags            []string `json:"tags"`
}

// headscale runs Headscale's command against the running server and
// decodes what it prints as JSON into out.
func headscale(ctx context.Context, env *agent.Env, out any, args ...string) error {
	argv := append([]string{"--config", headscaleConfig}, args...)
	argv = append(argv, "--output", "json")
	res, err := env.System.Exec.Run(ctx, system.Command{Path: headscaleBinary(), Args: argv, Timeout: time.Minute})
	if err != nil {
		var exit *system.ExitError
		if errors.As(err, &exit) {
			var said struct {
				Error string `json:"error"`
			}
			if json.Unmarshal([]byte(exit.Stderr), &said) == nil && said.Error != "" {
				return ErrHeadscale.New("reason", oneLineOf(said.Error))
			}
			return ErrHeadscale.New("reason", oneLineOf(exitMessage(err)))
		}
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(res.Stdout, out); err != nil {
		return fmt.Errorf("reading what headscale %s printed: %w", strings.Join(args, " "), err)
	}
	return nil
}

func oneLineOf(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// headscaleUp reports whether Headscale runs, which its command needs.
func headscaleUp(ctx context.Context, env *agent.Env) error {
	active, _, err := unitActive(ctx, env.System.Units, headscaleUnit)
	if err != nil {
		return err
	}
	if !active {
		return ErrMeshNotReady.New()
	}
	return nil
}

func listUsers(ctx context.Context, env *agent.Env) ([]hsUser, error) {
	var users []hsUser
	return users, headscale(ctx, env, &users, "users", "list")
}

func findUser(ctx context.Context, env *agent.Env, name string) (*hsUser, error) {
	users, err := listUsers(ctx, env)
	if err != nil {
		return nil, err
	}
	for i := range users {
		if users[i].Name == name {
			return &users[i], nil
		}
	}
	return nil, nil
}

var headscaleName = lazyregexp.New(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// HeadscaleUserInput names one of Headscale's users.
type HeadscaleUserInput struct {
	Name        string `json:"name" doc:"The user's name in Headscale"`
	DisplayName string `json:"displayName,omitempty" doc:"The name devices show for the user"`
	Email       string `json:"email,omitempty" doc:"The user's email address"`
}

// Validate implements agent.Input.
func (in HeadscaleUserInput) Validate() error {
	switch {
	case !headscaleName.MatchString(in.Name):
		return fmt.Errorf("%q isn't a Headscale user name", in.Name)
	case len(in.DisplayName) > 100 || !oneLine(in.DisplayName):
		return errors.New("the display name must be one line of at most 100 characters")
	case in.Email != "" && !emailPattern.MatchString(in.Email):
		return fmt.Errorf("%q isn't an email address", in.Email)
	}
	return nil
}

// HeadscaleUserOutput is a user as Headscale has it.
type HeadscaleUserOutput struct {
	agent.Result
	ID uint64 `json:"id,omitempty" doc:"The user's ID in Headscale; 0 in a preview of a user not made yet"`
	// DisplayName and Email are what Headscale has, which it keeps as it
	// made the user.
	DisplayName string `json:"displayName,omitempty" doc:"The display name Headscale has for the user"`
	Email       string `json:"email,omitempty" doc:"The email address Headscale has for the user"`
}

// EnsureHeadscaleUser makes a user in Headscale when it isn't there.
var EnsureHeadscaleUser = agent.Register(agent.Def[HeadscaleUserInput, HeadscaleUserOutput]{
	Name:    "home.EnsureHeadscaleUser",
	Summary: "Add a user to Headscale",
	Description: "Asks Headscale for its users and adds the user when it isn't one of them, with its display name and email address. " +
		"Headscale can't change those of a user it has, so it answers with the ones it has.",
	Effects: func(in HeadscaleUserInput) []system.Effect {
		return []system.Effect{{Type: system.EffectUser, Action: "create", Target: in.Name, Detail: "Headscale"}}
	},
	Run: func(ctx context.Context, env *agent.Env, in HeadscaleUserInput) (HeadscaleUserOutput, error) {
		effect := system.Effect{Type: system.EffectUser, Action: "create", Target: in.Name, Detail: "Headscale"}
		if active, _, err := unitActive(ctx, env.System.Units, headscaleUnit); err != nil {
			return HeadscaleUserOutput{}, err
		} else if !active {
			if env.Check {
				return HeadscaleUserOutput{Result: agent.Changed(effect)}, nil
			}
			return HeadscaleUserOutput{}, ErrMeshNotReady.New()
		}
		have, err := findUser(ctx, env, in.Name)
		if err != nil {
			return HeadscaleUserOutput{}, err
		}
		if have != nil {
			return HeadscaleUserOutput{ID: have.ID, DisplayName: have.DisplayName, Email: have.Email}, nil
		}
		if env.Check {
			return HeadscaleUserOutput{Result: agent.Changed(effect)}, nil
		}
		// Values go with their flags, so one that starts with a dash is
		// never read as a flag of its own.
		args := []string{"users", "create", in.Name}
		if in.DisplayName != "" {
			args = append(args, "--display-name="+in.DisplayName)
		}
		if in.Email != "" {
			args = append(args, "--email="+in.Email)
		}
		var made hsUser
		if err := headscale(ctx, env, &made, args...); err != nil {
			return HeadscaleUserOutput{}, err
		}
		return HeadscaleUserOutput{Result: agent.Changed(effect), ID: made.ID, DisplayName: made.DisplayName, Email: made.Email}, nil
	},
})

// HeadscaleNameInput names a user of Headscale.
type HeadscaleNameInput struct {
	Name string `json:"name" doc:"The user's name in Headscale"`
}

// Validate implements agent.Input.
func (in HeadscaleNameInput) Validate() error {
	if !headscaleName.MatchString(in.Name) {
		return fmt.Errorf("%q isn't a Headscale user name", in.Name)
	}
	return nil
}

// RemoveHeadscaleUser removes a user from Headscale with its devices.
var RemoveHeadscaleUser = agent.Register(agent.Def[HeadscaleNameInput, agent.Result]{
	Name:        "home.RemoveHeadscaleUser",
	Summary:     "Remove a user from Headscale",
	Description: "Removes a user's devices from the mesh network, then the user, when Headscale has them; a Headscale that isn't running has nothing to remove.",
	Effects: func(in HeadscaleNameInput) []system.Effect {
		return []system.Effect{{Type: system.EffectUser, Action: "delete", Target: in.Name, Detail: "Headscale"}}
	},
	Run: func(ctx context.Context, env *agent.Env, in HeadscaleNameInput) (agent.Result, error) {
		if active, _, err := unitActive(ctx, env.System.Units, headscaleUnit); err != nil || !active {
			return agent.Unchanged(), err
		}
		have, err := findUser(ctx, env, in.Name)
		if err != nil || have == nil {
			return agent.Unchanged(), err
		}
		effects := []system.Effect{{Type: system.EffectUser, Action: "delete", Target: in.Name, Detail: "Headscale"}}
		var nodes []hsNode
		if err := headscale(ctx, env, &nodes, "nodes", "list", "--user", in.Name); err != nil {
			return agent.Result{}, err
		}
		for _, n := range nodes {
			effects = append(effects, system.Effect{Type: system.EffectNetwork, Action: "remove", Target: n.GivenName, Detail: "a device of " + in.Name})
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		for _, n := range nodes {
			if err := headscale(ctx, env, nil, "nodes", "delete", "--identifier", strconv.FormatUint(n.ID, 10), "--force"); err != nil {
				return agent.Result{}, err
			}
		}
		if err := headscale(ctx, env, nil, "users", "destroy", "--identifier", strconv.FormatUint(have.ID, 10), "--force"); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effects...), nil
	},
})

// MeshKeyInput asks for a pre-auth key for one of Headscale's users.
type MeshKeyInput struct {
	User      string   `json:"user" doc:"The user's name in Headscale"`
	Reusable  bool     `json:"reusable,omitempty" doc:"Whether the key signs in several devices, rather than one"`
	Ephemeral bool     `json:"ephemeral,omitempty" doc:"Whether devices it signs in leave the network once they go offline, as containers do"`
	Hours     int      `json:"hours" doc:"How many hours the key works for"`
	Tags      []string `json:"tags,omitempty" doc:"Tags devices signed in with it get, such as tag:server"`
}

var meshTag = lazyregexp.New(`^tag:[a-z0-9][a-z0-9-]{0,62}$`)

// Validate implements agent.Input.
func (in MeshKeyInput) Validate() error {
	if !headscaleName.MatchString(in.User) {
		return fmt.Errorf("%q isn't a Headscale user name", in.User)
	}
	if in.Hours < 1 || in.Hours > 24*365 {
		return fmt.Errorf("a key works for 1 hour to a year, not %d hours", in.Hours)
	}
	for _, t := range in.Tags {
		if !meshTag.MatchString(t) {
			return fmt.Errorf("%q isn't a tag such as tag:server", t)
		}
	}
	return nil
}

// MeshKey is a pre-auth key as Headscale lists it.
type MeshKey struct {
	ID        uint64    `json:"id" doc:"The key's ID in Headscale"`
	Prefix    string    `json:"prefix" doc:"The key's first characters, which tell it apart: hskey-auth- and its prefix, as Headscale lists it"`
	Reusable  bool      `json:"reusable,omitempty" doc:"Whether it signs in several devices"`
	Ephemeral bool      `json:"ephemeral,omitempty" doc:"Whether its devices leave once offline"`
	Used      bool      `json:"used,omitempty" doc:"Whether a device signed in with it"`
	Expires   time.Time `json:"expires,omitzero" doc:"When it stops working"`
	Created   time.Time `json:"created,omitzero" doc:"When it was made"`
	Tags      []string  `json:"tags,omitempty" doc:"The tags its devices get"`
}

// Headscale makes keys of hskey-auth-, a prefix of keyPrefixLength
// characters and a dash, then the secret, which it keeps only a hash of: it
// lists them as hskey-auth-<prefix>-***. Keys from before it hashed them
// have no such form, and it lists them whole.
const (
	keyScheme       = "hskey-auth-"
	keyPrefixLength = 12
)

// keyPrefix is what a list shows of a key, which tells it apart from the
// others without what signs a device in: hskey-auth- with the key's
// prefix, or an older key's first characters.
func keyPrefix(key string) string {
	if rest, ok := strings.CutPrefix(key, keyScheme); ok {
		if len(rest) > keyPrefixLength {
			rest = rest[:keyPrefixLength]
		}
		return keyScheme + strings.TrimSuffix(rest, "-***")
	}
	if len(key) > keyPrefixLength {
		return key[:keyPrefixLength]
	}
	return key
}

func keyOf(k hsKey) MeshKey {
	return MeshKey{
		ID: k.ID, Prefix: keyPrefix(k.Key), Reusable: k.Reusable, Ephemeral: k.Ephemeral, Used: k.Used,
		Expires: k.Expiration.time(), Created: k.CreatedAt.time(), Tags: k.ACLTags,
	}
}

// NewMeshKey is a new pre-auth key, shown once.
type NewMeshKey struct {
	MeshKey
	Key string `json:"key" doc:"The key, which a device signs in with and which isn't shown again"`
}

// CreateMeshKey makes a pre-auth key in Headscale.
var CreateMeshKey = agent.Register(agent.Def[MeshKeyInput, NewMeshKey]{
	Name:    "home.CreateMeshKey",
	Summary: "Make a pre-auth key",
	Description: "Asks Headscale for a pre-auth key of one of its users, which signs a device in to the mesh network with tailscale up --auth-key. " +
		"The key is answered once; Headscale lists only its first characters after.",
	Sensitive: true,
	Run: func(ctx context.Context, env *agent.Env, in MeshKeyInput) (NewMeshKey, error) {
		if err := headscaleUp(ctx, env); err != nil {
			return NewMeshKey{}, err
		}
		user, err := findUser(ctx, env, in.User)
		if err != nil {
			return NewMeshKey{}, err
		}
		if user == nil {
			return NewMeshKey{}, ErrMeshUserNotReady.New("user", in.User)
		}
		if env.Check {
			return NewMeshKey{}, nil
		}
		args := []string{"preauthkeys", "create", "--user", strconv.FormatUint(user.ID, 10), "--expiration", strconv.Itoa(in.Hours) + "h"}
		if in.Reusable {
			args = append(args, "--reusable")
		}
		if in.Ephemeral {
			args = append(args, "--ephemeral")
		}
		if len(in.Tags) > 0 {
			args = append(args, "--tags", strings.Join(in.Tags, ","))
		}
		var k hsKey
		if err := headscale(ctx, env, &k, args...); err != nil {
			return NewMeshKey{}, err
		}
		if k.Key == "" {
			return NewMeshKey{}, ErrHeadscale.New("reason", "it answered without a key")
		}
		return NewMeshKey{MeshKey: keyOf(k), Key: k.Key}, nil
	},
})

// MeshKeys are a user's pre-auth keys.
type MeshKeys struct {
	Keys []MeshKey `json:"keys" doc:"The keys, newest first"`
}

// ListMeshKeys lists a user's pre-auth keys, by their first characters.
var ListMeshKeys = agent.Register(agent.Def[HeadscaleNameInput, MeshKeys]{
	Name:        "home.ListMeshKeys",
	Summary:     "List a user's pre-auth keys",
	Description: "Asks Headscale for the pre-auth keys of one of its users and answers with their first characters, whether they were used and when they expire; never the keys.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in HeadscaleNameInput) (MeshKeys, error) {
		out := MeshKeys{Keys: []MeshKey{}}
		if err := headscaleUp(ctx, env); err != nil {
			return out, err
		}
		var keys []hsKey
		if err := headscale(ctx, env, &keys, "preauthkeys", "list"); err != nil {
			return out, err
		}
		for _, k := range keys {
			if k.User != nil && k.User.Name == in.Name {
				out.Keys = append(out.Keys, keyOf(k))
			}
		}
		slices.SortFunc(out.Keys, func(a, b MeshKey) int { return b.Created.Compare(a.Created) })
		return out, nil
	},
})

// MeshKeyIDInput names a pre-auth key of a user.
type MeshKeyIDInput struct {
	User string `json:"user" doc:"The user's name in Headscale"`
	ID   uint64 `json:"id" doc:"The key's ID in Headscale"`
}

// Validate implements agent.Input.
func (in MeshKeyIDInput) Validate() error {
	if !headscaleName.MatchString(in.User) || in.ID == 0 {
		return errors.New("name a user and one of their keys")
	}
	return nil
}

// ExpireMeshKey makes a pre-auth key stop working.
var ExpireMeshKey = agent.Register(agent.Def[MeshKeyIDInput, agent.Result]{
	Name:        "home.ExpireMeshKey",
	Summary:     "Expire a pre-auth key",
	Description: "Makes one of a user's pre-auth keys stop working now. Devices already signed in with it stay.",
	Effects: func(in MeshKeyIDInput) []system.Effect {
		return []system.Effect{{Type: system.EffectUser, Action: "expire", Target: fmt.Sprintf("key %d of %s", in.ID, in.User)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in MeshKeyIDInput) (agent.Result, error) {
		if err := headscaleUp(ctx, env); err != nil {
			return agent.Result{}, err
		}
		var keys []hsKey
		if err := headscale(ctx, env, &keys, "preauthkeys", "list"); err != nil {
			return agent.Result{}, err
		}
		i := slices.IndexFunc(keys, func(k hsKey) bool { return k.ID == in.ID && k.User != nil && k.User.Name == in.User })
		if i < 0 {
			return agent.Result{}, ErrNoKey.New("user", in.User, "key", strconv.FormatUint(in.ID, 10))
		}
		if exp := keys[i].Expiration.time(); !exp.IsZero() && !exp.After(time.Now()) {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectUser, Action: "expire", Target: fmt.Sprintf("key %d of %s", in.ID, in.User)}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if err := headscale(ctx, env, nil, "preauthkeys", "expire", "--id", strconv.FormatUint(in.ID, 10)); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// MeshNode is a device of the mesh network.
type MeshNode struct {
	ID              uint64    `json:"id" doc:"The device's ID in Headscale"`
	Name            string    `json:"name" doc:"The device's name on the network"`
	Hostname        string    `json:"hostname,omitempty" doc:"The name the device gave itself"`
	User            string    `json:"user,omitempty" doc:"The user it belongs to"`
	Addresses       []string  `json:"addresses,omitempty" doc:"Its addresses on the network"`
	Online          bool      `json:"online" doc:"Whether it is online"`
	LastSeen        time.Time `json:"lastSeen,omitzero" doc:"When it was last seen"`
	Expires         time.Time `json:"expires,omitzero" doc:"When it has to sign in again"`
	Created         time.Time `json:"created,omitzero" doc:"When it joined"`
	ApprovedRoutes  []string  `json:"approvedRoutes,omitempty" doc:"The networks it may route for others"`
	AvailableRoutes []string  `json:"availableRoutes,omitempty" doc:"The networks it offers to route"`
	Tags            []string  `json:"tags,omitempty" doc:"Its tags"`
}

func nodeOf(n hsNode) MeshNode {
	out := MeshNode{
		ID: n.ID, Name: n.GivenName, Hostname: n.Name, Addresses: n.IPAddresses, Online: n.Online,
		LastSeen: n.LastSeen.time(), Expires: n.Expiry.time(), Created: n.CreatedAt.time(),
		ApprovedRoutes: n.ApprovedRoutes, AvailableRoutes: n.AvailableRoutes, Tags: n.Tags,
	}
	if out.Name == "" {
		out.Name = n.Name
	}
	if n.User != nil {
		out.User = n.User.Name
	}
	return out
}

// MeshNodes are the devices of the mesh network.
type MeshNodes struct {
	Up    bool       `json:"up" doc:"Whether Headscale answered"`
	Nodes []MeshNode `json:"nodes" doc:"The devices, by name"`
	Users []string   `json:"users" doc:"Headscale's users"`
}

// ListMeshNodes lists the devices of the mesh network and its users.
var ListMeshNodes = agent.Register(agent.Def[NoInput, MeshNodes]{
	Name:        "home.ListMeshNodes",
	Summary:     "List the mesh network's devices",
	Description: "Asks Headscale for its devices, with their addresses, whether they are online and the routes they offer, and for its users.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, _ NoInput) (MeshNodes, error) {
		out := MeshNodes{Nodes: []MeshNode{}, Users: []string{}}
		if active, _, err := unitActive(ctx, env.System.Units, headscaleUnit); err != nil || !active {
			return out, err
		}
		var nodes []hsNode
		if err := headscale(ctx, env, &nodes, "nodes", "list"); err != nil {
			return out, err
		}
		users, err := listUsers(ctx, env)
		if err != nil {
			return out, err
		}
		out.Up = true
		for _, n := range nodes {
			out.Nodes = append(out.Nodes, nodeOf(n))
		}
		slices.SortFunc(out.Nodes, func(a, b MeshNode) int { return strings.Compare(a.Name, b.Name) })
		for _, u := range users {
			out.Users = append(out.Users, u.Name)
		}
		return out, nil
	},
})

// MeshNodeInput names a device of the mesh network.
type MeshNodeInput struct {
	ID uint64 `json:"id" doc:"The device's ID in Headscale"`
	// Routes are what the device may route for others, for ApproveRoutes.
	Routes []string `json:"routes,omitempty" doc:"The networks the device may route for others"`
}

// Validate implements agent.Input.
func (in MeshNodeInput) Validate() error {
	if in.ID == 0 {
		return errors.New("name a device")
	}
	for _, r := range in.Routes {
		if p, err := netip.ParsePrefix(r); err != nil || p.Addr().Zone() != "" || p != p.Masked() {
			return fmt.Errorf("%q isn't a network such as 192.168.1.0/24", r)
		}
	}
	return nil
}

func findNode(ctx context.Context, env *agent.Env, id uint64) (*hsNode, error) {
	var nodes []hsNode
	if err := headscale(ctx, env, &nodes, "nodes", "list"); err != nil {
		return nil, err
	}
	for i := range nodes {
		if nodes[i].ID == id {
			return &nodes[i], nil
		}
	}
	return nil, ErrNoNode.New("node", strconv.FormatUint(id, 10))
}

// RemoveMeshNode takes a device off the mesh network.
var RemoveMeshNode = agent.Register(agent.Def[MeshNodeInput, agent.Result]{
	Name:        "home.RemoveMeshNode",
	Summary:     "Remove a device from the mesh network",
	Description: "Removes a device from Headscale, so it leaves the mesh network until it signs in again with a new key.",
	Effects: func(in MeshNodeInput) []system.Effect {
		return []system.Effect{{Type: system.EffectNetwork, Action: "remove", Target: fmt.Sprintf("device %d", in.ID)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in MeshNodeInput) (agent.Result, error) {
		if err := headscaleUp(ctx, env); err != nil {
			return agent.Result{}, err
		}
		n, err := findNode(ctx, env, in.ID)
		if err != nil {
			return agent.Result{}, err
		}
		effect := system.Effect{Type: system.EffectNetwork, Action: "remove", Target: nodeOf(*n).Name}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if err := headscale(ctx, env, nil, "nodes", "delete", "--identifier", strconv.FormatUint(in.ID, 10), "--force"); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// ApproveMeshRoutes lets a device route networks for the others, such as
// the home network a device at home offers.
var ApproveMeshRoutes = agent.Register(agent.Def[MeshNodeInput, agent.Result]{
	Name:        "home.ApproveMeshRoutes",
	Summary:     "Approve the networks a device routes",
	Description: "Makes the networks a device of the mesh network may route for the others exactly the ones given; none takes them all back.",
	Effects: func(in MeshNodeInput) []system.Effect {
		return []system.Effect{{Type: system.EffectNetwork, Action: "route", Target: fmt.Sprintf("device %d", in.ID), Detail: strings.Join(in.Routes, ", ")}}
	},
	Run: func(ctx context.Context, env *agent.Env, in MeshNodeInput) (agent.Result, error) {
		if err := headscaleUp(ctx, env); err != nil {
			return agent.Result{}, err
		}
		n, err := findNode(ctx, env, in.ID)
		if err != nil {
			return agent.Result{}, err
		}
		want := slices.Sorted(slices.Values(in.Routes))
		have := slices.Sorted(slices.Values(n.ApprovedRoutes))
		if slices.Equal(want, have) {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectNetwork, Action: "route", Target: nodeOf(*n).Name, Detail: strings.Join(want, ", ")}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if err := headscale(ctx, env, nil, "nodes", "approve-routes", "--identifier", strconv.FormatUint(in.ID, 10), "--routes", strings.Join(want, ",")); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// releaseDir is the directory of the pinned release, for tests and the
// uninstall's check.
func releaseDir() string {
	return path.Clean(modules.RuntimeDir(headscaleUpstream, headscaleRelease.Version))
}
