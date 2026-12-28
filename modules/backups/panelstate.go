package backups

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// A backup of the server holds the panel's own state beside its data: a
// consistent copy of the panel's database, its secrets as they are kept
// encrypted, and the key they are encrypted with, which is otherwise
// sealed to this machine. The backup key encrypts all of it at the
// destination. Restoring the server puts them back and reseals the key
// for the new machine.

// panelStateFile is where the panel's state goes in the server's staging,
// and serverDataFile what the same backup holds of the server's own data.
const (
	panelStateFile = "panel/state.tar.gz"
	serverDataFile = "panel/server.json"
)

// ServerData is what a backup of the server holds of the data that
// belongs to the server rather than an account, beside the panel's state:
// its resources' and the policy's further directories. The panel's state
// was copied before the backup that holds it was taken, so it can't list
// that backup; a restore of the server reads this instead.
type ServerData struct {
	Resources []PointResource `json:"resources,omitempty" maxItems:"100000" doc:"The server's resources whose data the backup holds"`
	Paths     []string        `json:"paths,omitempty" maxItems:"64" doc:"The further directories the backup holds"`
	// Lacks are what the backup should hold of it but doesn't.
	Lacks []Lack `json:"lacks,omitempty" maxItems:"100000" doc:"What the backup should hold of it but doesn't, since it couldn't be read"`
}

// Validate checks what a backup says it holds before a restore relies on
// it: resources by their IDs, their data in places restores reach, and
// their dumps in the server's staging.
func (d ServerData) Validate() error {
	if len(d.Resources) > 100000 || len(d.Paths) > 64 || len(d.Lacks) > 100000 {
		return fmt.Errorf("a backup of the server holds at most 100000 resources and 64 further directories")
	}
	for _, r := range d.Resources {
		if !r.ID.Valid() || r.Kind == "" || len(r.Kind) > 128 || !printable(r.Kind) || len(r.Title) > 256 || len(r.Paths) > 64 {
			return fmt.Errorf("the resource %q isn't one a backup of the server holds", r.ID)
		}
		for _, p := range r.Paths {
			if checkPath(p) != nil {
				return fmt.Errorf("%q isn't a path a resource's data is at", p)
			}
		}
		if r.Dumps != "" && (checkPlainPath(r.Dumps) != nil || !underAny(r.Dumps, []string{stagingOf(store.ServerScope()) + "/dumps"})) {
			return fmt.Errorf("%q isn't where the server's dumps are", r.Dumps)
		}
	}
	for _, p := range d.Paths {
		if checkPath(p) != nil || !underAny(p, restoreRoots) {
			return fmt.Errorf("%q isn't a directory a backup of the server takes", p)
		}
	}
	for _, l := range d.Lacks {
		if l.Resource != "" && !l.Resource.Valid() || l.Path != "" && checkPath(l.Path) != nil || len(l.What) > 1024 {
			return fmt.Errorf("%q isn't something a backup of the server lacks", l.What)
		}
	}
	return nil
}

// Names in the archive of the panel's state.
const (
	stateDatabase   = "state.db"
	stateSecrets    = "secrets"
	stateKeyFile    = "secrets.key"
	stateCredential = "credential"
	// stateSetup is how far the setup wizard got, which a restored panel
	// keeps, so a server set up before isn't offered the wizard again. It
	// is the setup API's ProgressFile, named here rather than imported so
	// that linking backups doesn't add the wizard's operations to the API.
	stateSetup = "setup.json"
	// stateStick is what the USB stick of a server that runs from one keeps
	// of it, its name, network, keys and login, so that another stick can
	// make the same server. Only such servers have it.
	stateStick = "stick.tar"
	// stateUsers are the users and groups of Racksail's services and shares
	// with their numbers, by which the files that stay on the server's pools,
	// and those its backups hold, are theirs. A backup by an earlier release
	// doesn't have it.
	stateUsers = "users.json"
)

// panelStater writes a copy of the panel's state, and says whether the panel
// can go on with another's.
type panelStater interface {
	// Save writes the panel's state, as a gzipped tar of its database,
	// its secrets and their key, and the setup wizard's progress, to w.
	Save(ctx context.Context, w io.Writer) error
	// Reads reports whether this release can read a panel's database, in a
	// file: a newer one's it can't.
	Reads(ctx context.Context, database string) (bool, error)
}

// stater returns what copies the panel's state: the one set for tests,
// or the panel's own when its state is in a database the module can copy.
func (m *Module) stater(svc *modules.Services) panelStater {
	m.mu.Lock()
	set := m.panelState
	m.mu.Unlock()
	if set != nil {
		return set
	}
	if svc == nil || svc.Config.Paths.State == "" {
		return nil
	}
	sq, ok := svc.Store.(*store.SQLite)
	if !ok {
		return nil
	}
	return livePanel{db: sq.DB(), state: svc.Config.Paths.State, agent: svc.Agent, onStick: svc.Stick.OnStick()}
}

func (m *Module) hasPanelState(svc *modules.Services) bool { return m.stater(svc) != nil }

// livePanel copies the running panel's state.
type livePanel struct {
	db    *store.DB
	state string
	agent agent.Client
	// onStick says that the server runs from a USB stick.
	onStick bool
}

// Reads implements panelStater.
func (p livePanel) Reads(ctx context.Context, database string) (bool, error) {
	return p.db.Reads(ctx, database)
}

// Save implements panelStater: the database is copied as it is at one
// moment, so writes during the copy don't tear it.
func (p livePanel) Save(ctx context.Context, w io.Writer) error {
	tmp, err := os.MkdirTemp(p.state, ".backup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	db := filepath.Join(tmp, stateDatabase)
	if err := p.db.CopyTo(ctx, db); err != nil {
		return fmt.Errorf("copying the panel's database: %w", err)
	}
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	add := func(name, file string) error {
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: info.Size(), ModTime: info.ModTime().UTC(), Format: tar.FormatPAX}); err != nil {
			return err
		}
		_, err = io.Copy(tw, f)
		return err
	}
	if err := add(stateDatabase, db); err != nil {
		return err
	}
	dir := filepath.Join(p.state, stateSecrets)
	err = filepath.WalkDir(dir, func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, file)
		if err != nil {
			return err
		}
		return add(stateSecrets+"/"+filepath.ToSlash(rel), file)
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, name := range []string{stateKeyFile, stateSetup} {
		if _, err := os.Stat(filepath.Join(p.state, name)); err == nil {
			if err := add(name, filepath.Join(p.state, name)); err != nil {
				return err
			}
		}
	}
	addData := func(name string, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), ModTime: time.Now().UTC(), Format: tar.FormatPAX}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	if p.agent != nil {
		if cred, err := agent.UnsealCredential.Call(ctx, p.agent, agent.CredentialInput{Name: secrets.CredentialName}, agent.CallOptions{}); err == nil && len(cred.Value) > 0 {
			if err := addData(stateCredential, cred.Value); err != nil {
				return err
			}
		}
		users, err := agent.ListServiceUsers.Call(ctx, p.agent, agent.Empty{}, agent.CallOptions{})
		if err != nil {
			return fmt.Errorf("listing the users of Racksail's services: %w", err)
		}
		data, err := json.Marshal(users)
		if err != nil {
			return err
		}
		if err := addData(stateUsers, data); err != nil {
			return err
		}
		if p.onStick {
			kept, err := agent.ReadStickSettings.Call(ctx, p.agent, agent.Empty{}, agent.CallOptions{})
			if err != nil {
				return fmt.Errorf("reading what the USB stick keeps: %w", err)
			}
			if len(kept.Packed) > 0 {
				if err := addData(stateStick, kept.Packed); err != nil {
					return err
				}
			}
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// stagePanel puts a copy of the panel's state in the server's staging,
// and what the backup holds of the server's own data beside it.
func (m *Module) stagePanel(ctx context.Context, svc *modules.Services, dir string, data ServerData) (err error) {
	st := m.stater(svc)
	if st == nil {
		return nil
	}
	streamer, ok := svc.Agent.(agent.Streamer)
	if !ok {
		return errors.New("the agent can't take files here")
	}
	file := path.Join(dir, panelStateFile)
	defer func() {
		if err != nil {
			// Half of the state would only look like all of it.
			_, _ = agent.RemovePath.Call(context.WithoutCancel(ctx), svc.Agent, agent.RemovePathInput{Path: path.Dir(file), Recursive: true}, agent.CallOptions{})
		}
	}()
	if _, err := agent.EnsureDir.Call(ctx, svc.Agent, agent.EnsureDirInput{Path: path.Dir(file), Mode: 0o700, Parents: true}, agent.CallOptions{}); err != nil {
		return err
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if _, err := agent.WriteFile.Call(ctx, svc.Agent, agent.WriteFileInput{Path: path.Join(dir, serverDataFile), Content: raw, Mode: 0o600}, agent.CallOptions{}); err != nil {
		return err
	}
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(st.Save(ctx, pw)) }()
	err = streamer.Upload(ctx, agent.UploadInput{Path: file, Mode: 0o600}, pr)
	pr.CloseWithError(err)
	return err
}

// ServerRestoreMarker is what a server's restore leaves for the restored
// panel, which puts the data of the server and its accounts back once it
// has started, and removes it when that is over.
type ServerRestoreMarker struct {
	// Snapshot is the backup of the server the panel's state came from,
	// at Destination, taken at Time.
	Snapshot    string   `json:"snapshot" doc:"The backup of the server the panel's state came from"`
	Destination store.ID `json:"destination,omitempty" doc:"The destination it is at, as the restored panel knows it"`
	Location    string   `json:"location" doc:"Where its repository is, without credentials"`
	// Repository tells the destination too when its repository is somewhere
	// else now than the restored panel's settings say.
	Repository string    `json:"repository,omitempty" doc:"The repository's own ID, which stays the same wherever it is copied"`
	Time       time.Time `json:"time" doc:"When the backup was taken"`
	// Policy is the policy whose backup it is. The restored panel was
	// saved in the middle of that.
	Policy store.ID `json:"policy,omitempty" doc:"The policy that took the backup"`
	// Started is when the restore began.
	Started time.Time `json:"started" doc:"When the restore began"`
	// Server is what the same backup holds of the server's own data.
	Server ServerData `json:"server" doc:"What the backup holds of the data that belongs to the server rather than an account"`
}

// markerFile is where the marker is kept until the restored panel is done.
const markerFile = WorkDir + "/server-restore.json"

// markerMaxBytes is how large a marker can be: what the server holds of
// its own is a list of its resources.
const markerMaxBytes = 32 << 20

// restoredState is where the panel's restored state is unpacked before it
// takes the running state's place.
const restoredState = WorkDir + "/panel-restore"

// PanelStateInput puts a restored panel's state in place.
type PanelStateInput struct {
	// Archive is the panel's state as a backup holds it, restored into the
	// backups' staging.
	Archive string `json:"archive" doc:"The panel's state as a backup of the server holds it, restored into the backups' staging"`
	// Marker is what the restored panel finishes the restore with; there
	// is none when the archive comes without a backup of any data.
	Marker *ServerRestoreMarker `json:"marker,omitempty" doc:"What the restored panel finishes the restore with; left out when the panel's state is all there is to restore"`
}

// Validate implements agent.Input.
func (in PanelStateInput) Validate() error {
	if !strings.HasPrefix(in.Archive, StagingDir+"/") || path.Clean(in.Archive) != in.Archive || path.Base(in.Archive) != "state.tar.gz" {
		return fmt.Errorf("the panel's state comes from a restore in %s", StagingDir)
	}
	if in.Marker == nil {
		return nil
	}
	if !snapshotIDPattern.MatchString(in.Marker.Snapshot) || len(in.Marker.Location) > 1024 || !printable(in.Marker.Location) ||
		in.Marker.Repository != "" && !snapshotIDPattern.MatchString(in.Marker.Repository) || in.Marker.Policy != "" && !in.Marker.Policy.Valid() {
		return fmt.Errorf("the restore's marker names no backup")
	}
	return in.Marker.Server.Validate()
}

// panelUnit is the panel's service, which a restore stops while the
// state under it changes, and starts again.
const panelUnit = "racksail-panel.service"

// panelUser owns the panel's state.
const panelUser = "racksail"

var secretFilePattern = lazyregexp.New(`^[A-Za-z0-9_.-]{1,200}(/[A-Za-z0-9_.-]{1,200}){0,4}$`)

// RestorePanelState puts the panel's state from a backup of the server in
// place of the running one: it checks the state, then stops the panel,
// keeps what was there aside, puts the restored database and secrets in
// place, seals their key for this machine and starts the panel again,
// which then puts each account's data back. The panel goes away while it
// does that, so the work goes on after the operation answers.
var RestorePanelState = agent.Register(agent.Def[PanelStateInput, agent.Result]{
	Name:    "backups.RestorePanelState",
	Summary: "Put a restored panel's state in place",
	Description: "Checks the panel's state a backup of the server holds, then stops the panel, keeps its current database and secrets aside, " +
		"puts the restored ones in place with their key sealed for this machine, and starts the panel again. It answers once the state is checked; " +
		"the panel restarts right after.",
	Sensitive: true,
	Effects: func(in PanelStateInput) []system.Effect {
		return panelStateEffects()
	},
	Run: func(ctx context.Context, env *agent.Env, in PanelStateInput) (agent.Result, error) {
		staging := env.System.Files.Beneath(StagingDir)
		if _, err := staging.Stat(ctx, in.Archive); err != nil {
			return agent.Result{}, err
		}
		if env.Check {
			return agent.Changed(panelStateEffects()...), nil
		}
		work := env.System.Files.Beneath(system.StateDir)
		if err := work.RemoveAll(ctx, restoredState); err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		if err := ensureDir(ctx, work, restoredState, 0o700); err != nil {
			return agent.Result{}, err
		}
		t, err := work.OpenTree(ctx, WorkDir)
		if err != nil {
			return agent.Result{}, err
		}
		archive := strings.TrimPrefix(in.Archive, WorkDir+"/")
		_, err = system.Unpack(ctx, t, system.UnpackSpec{Archive: archive, Dest: path.Base(restoredState), Format: system.FormatTarGz, Merge: true, MaxBytes: 64 << 30, MaxEntries: 1 << 20})
		t.Close()
		if err != nil {
			return agent.Result{}, fmt.Errorf("unpacking the panel's state: %w", err)
		}
		if err := checkRestoredState(ctx, work); err != nil {
			return agent.Result{}, err
		}
		if in.Marker == nil {
			err = work.Remove(ctx, markerFile)
			if errors.Is(err, system.ErrNotFound) {
				err = nil
			}
		} else {
			var marker []byte
			if marker, err = json.Marshal(in.Marker); err == nil {
				err = work.WriteFile(ctx, markerFile, marker, 0o600, system.Owner{})
			}
		}
		if err != nil {
			return agent.Result{}, err
		}
		// The panel that asked is stopped by what follows, so the swap
		// outlives the call.
		go swapPanelState(context.WithoutCancel(ctx), env)
		return agent.Changed(panelStateEffects()...), nil
	},
})

func panelStateEffects() []system.Effect {
	return []system.Effect{
		{Type: system.EffectService, Action: "restart", Target: panelUnit},
		{Type: system.EffectFile, Action: "replace", Target: system.StateDir + "/" + stateDatabase, Destructive: true},
		{Type: system.EffectFile, Action: "replace", Target: system.StateDir + "/" + stateSecrets, Destructive: true},
		{Type: system.EffectFile, Action: "replace", Target: system.StateDir + "/" + stateSetup},
		{Type: system.EffectFile, Action: "write", Target: system.RestoredStateFile},
	}
}

// checkRestoredState checks what was unpacked: the database is there and
// every other name is one the panel's state has.
func checkRestoredState(ctx context.Context, work system.Files) error {
	info, err := work.Stat(ctx, restoredState+"/"+stateDatabase)
	if err != nil || !info.Mode.IsRegular() {
		return ErrServerRestore.New("reason", "the backup holds no copy of the panel's database")
	}
	entries, err := work.ReadDir(ctx, restoredState)
	if err != nil {
		return err
	}
	for _, e := range entries {
		switch name := path.Base(e.Path); {
		case name == stateDatabase || name == stateKeyFile || name == stateCredential || name == stateSetup || name == stateStick || name == stateUsers:
			if !e.Mode.IsRegular() {
				return ErrServerRestore.New("reason", name+" isn't a file")
			}
		case name == stateSecrets:
			if !e.IsDir() {
				return ErrServerRestore.New("reason", "the secrets aren't a directory")
			}
		default:
			return ErrServerRestore.New("reason", "the backup's copy of the panel's state holds "+name+", which the panel's state doesn't")
		}
	}
	return nil
}

// swapPanelState stops the panel, keeps its state aside, puts the
// restored state in place and starts the panel again.
func swapPanelState(ctx context.Context, env *agent.Env) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	log := func(msg string, args ...any) {
		if env.Log != nil {
			env.Log.Info(msg, args...)
		}
	}
	units := env.System.Units
	if err := units.Stop(ctx, panelUnit); err != nil && !errors.Is(err, system.ErrNotFound) {
		log("stopping the panel to restore its state", "error", err)
	}
	if err := placePanelState(ctx, env); err != nil {
		log("the restored panel's state couldn't be put in place, so the panel starts as it was", "error", err)
	}
	if err := units.Start(ctx, panelUnit); err != nil && !errors.Is(err, system.ErrNotFound) {
		log("starting the restored panel", "error", err)
	}
}

// placePanelState moves the running state aside and the restored one in.
// When that fails, the running state goes back.
func placePanelState(ctx context.Context, env *agent.Env) error {
	state := env.System.Files.Beneath(system.StateDir)
	aside := WorkDir + "/replaced-" + time.Now().UTC().Format("20060102T150405")
	if err := ensureDir(ctx, state, aside, 0o700); err != nil {
		return err
	}
	key := panelKey(ctx, env)
	// The wizard's progress goes with the database it describes: the
	// running panel's is kept aside with it, and the restored one, when
	// the backup holds it, takes its place.
	names := []string{stateDatabase, stateDatabase + "-wal", stateDatabase + "-shm", stateSecrets, stateKeyFile, stateSetup, path.Base(system.RestoredStateFile)}
	var moved []string
	var err error
	for _, name := range names {
		if _, gone := state.Stat(ctx, system.StateDir+"/"+name); errors.Is(gone, system.ErrNotFound) {
			continue
		}
		if err = state.Rename(ctx, system.StateDir+"/"+name, aside+"/"+name); err != nil {
			break
		}
		moved = append(moved, name)
	}
	if err == nil {
		if err = placeRestored(ctx, env, state); err == nil {
			return nil
		}
		// What is there of the restored state would be in the way.
		for _, name := range names {
			_ = state.RemoveAll(ctx, system.StateDir+"/"+name)
		}
	}
	problems := []error{err}
	for _, name := range moved {
		problems = append(problems, state.Rename(ctx, aside+"/"+name, system.StateDir+"/"+name))
	}
	if len(key) > 0 && !bytes.Equal(panelKey(ctx, env), key) {
		problems = append(problems, sealPanelKey(ctx, env, key))
	}
	if err := state.Remove(ctx, markerFile); !errors.Is(err, system.ErrNotFound) {
		problems = append(problems, err)
	}
	return errors.Join(problems...)
}

// placeRestored puts the restored state where the panel's is, once that is
// out of the way.
func placeRestored(ctx context.Context, env *agent.Env, state system.Files) error {
	owner := system.Owner{User: panelUser, Group: panelUser}
	if _, err := env.System.Users.LookupUser(ctx, panelUser); err != nil {
		owner = system.Owner{}
	}
	restored := env.System.Files.Beneath(system.StateDir)
	copyFile := func(from, to string) error {
		r, err := restored.Open(ctx, from)
		if err != nil {
			return err
		}
		defer r.Close()
		return state.WriteFrom(ctx, to, r, 0o600, owner)
	}
	if err := copyFile(restoredState+"/"+stateDatabase, system.StateDir+"/"+stateDatabase); err != nil {
		return err
	}
	if err := state.Mkdir(ctx, system.StateDir+"/"+stateSecrets, 0o700, owner); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	var walk func(dir string) error
	walk = func(dir string) error {
		entries, err := restored.ReadDir(ctx, restoredState+"/"+stateSecrets+dir)
		if errors.Is(err, system.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, e := range entries {
			rel := dir + "/" + path.Base(e.Path)
			if !secretFilePattern.MatchString(strings.TrimPrefix(rel, "/")) {
				continue
			}
			switch {
			case e.IsDir():
				if err := state.Mkdir(ctx, system.StateDir+"/"+stateSecrets+rel, 0o700, owner); err != nil && !errors.Is(err, system.ErrExists) {
					return err
				}
				if err := walk(rel); err != nil {
					return err
				}
			case e.Mode.IsRegular():
				if err := copyFile(restoredState+"/"+stateSecrets+rel, system.StateDir+"/"+stateSecrets+rel); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(""); err != nil {
		return err
	}
	for _, name := range []string{stateKeyFile, stateSetup} {
		if _, err := restored.Stat(ctx, restoredState+"/"+name); err == nil {
			if err := copyFile(restoredState+"/"+name, system.StateDir+"/"+name); err != nil {
				return err
			}
		}
	}
	// The panel sets up what this state describes, and doesn't go on with
	// what the panel it is from was doing.
	if err := state.WriteFile(ctx, system.RestoredStateFile, []byte("restored\n"), 0o600, owner); err != nil {
		return err
	}
	if key, err := restored.ReadFile(ctx, restoredState+"/"+stateCredential, 64<<10); err == nil && len(key) > 0 {
		if err := sealPanelKey(ctx, env, key); err != nil {
			return err
		}
	}
	// The panel can start as the restored one now, whatever comes of these.
	if err := errors.Join(placeStickSettings(ctx, env, restored), placeUsers(ctx, env, restored), restored.RemoveAll(ctx, restoredState)); err != nil && env.Log != nil {
		env.Log.Warn("the restored panel's state is in place, but not all that goes with it", "error", err)
	}
	return nil
}

// panelKey is the key of the panel's secrets as it is sealed for this
// machine, or nil when there is none that opens.
func panelKey(ctx context.Context, env *agent.Env) []byte {
	in, _ := json.Marshal(agent.CredentialInput{Name: secrets.CredentialName})
	raw, err := agent.UnsealCredential.Invoke(ctx, env, in)
	var out agent.CredentialValue
	if err != nil || json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out.Value
}

// sealPanelKey seals a key of the panel's secrets for this machine, in the
// place of the one there was.
func sealPanelKey(ctx context.Context, env *agent.Env, key []byte) error {
	remove, _ := json.Marshal(agent.CredentialInput{Name: secrets.CredentialName})
	if _, err := agent.RemoveCredential.Invoke(ctx, env, remove); err != nil {
		return err
	}
	seal, _ := json.Marshal(agent.SealCredentialInput{Name: secrets.CredentialName, Value: key})
	_, err := agent.SealCredential.Invoke(ctx, env, seal)
	return err
}

// placeStickSettings gives a new server that runs from a USB stick what the
// stick of the restored one kept, if that ran from one too. No other server
// takes it.
func placeStickSettings(ctx context.Context, env *agent.Env, restored system.Files) error {
	isNew, err := usb.NoteRestored(ctx, env.System.Files)
	if err != nil || !isNew {
		return err
	}
	packed, err := restored.ReadFile(ctx, restoredState+"/"+stateStick, 64<<20)
	if errors.Is(err, system.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return usb.TakeSettings(ctx, env.System, packed, func(msg string) {
		if env.Log != nil {
			env.Log.Info(msg)
		}
	})
}

// placeUsers makes the users and groups of the restored server's services and
// shares with the numbers they had there, before anything that is set up takes
// one of those, so the files that come back, and those that stayed on its
// pools, are theirs.
func placeUsers(ctx context.Context, env *agent.Env, restored system.Files) error {
	data, err := restored.ReadFile(ctx, restoredState+"/"+stateUsers, 4<<20)
	if errors.Is(err, system.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var had agent.ServiceUsers
	if err := json.Unmarshal(data, &had); err != nil {
		return fmt.Errorf("the users of the restored server's services: %w", err)
	}
	others, err := agent.MakeServiceUsers(ctx, env.System.Users, had)
	if len(others) > 0 && env.Log != nil {
		env.Log.Warn("some have another number here than on the restored server, so files of theirs that stayed on its pools or come back belong to somebody else", "users", strings.Join(others, ", "))
	}
	return err
}
