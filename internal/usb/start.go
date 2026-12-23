package usb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The phases a server that runs from a stick can be in.
const (
	// PhaseNew says nobody has chosen yet where its data goes, so all of it
	// is in memory.
	PhaseNew = system.StickNew
	// PhaseReady says its data pool is in place.
	PhaseReady = system.StickReady
	// PhaseWaiting says its data pool isn't there, so it runs without its
	// data and the panel only says what is missing.
	PhaseWaiting = system.StickWaiting
)

// State is what a start found, for the panel.
type State struct {
	Phase string `json:"phase" enum:"new,ready,waiting" doc:"new until the server's data has a place, ready with its data pool, waiting while that pool isn't there"`
	Stick string `json:"stick" doc:"The file system of the stick the server started from"`
	Image string `json:"image" doc:"The image it runs"`
	// Layers are the files that image is made of.
	Layers []string `json:"layers,omitempty" doc:"The files that image is made of, each named after its kind and its checksum"`
	// Trial says that this is the first start with that image, which has to
	// prove itself before the stick starts it again.
	Trial bool `json:"trial,omitempty" doc:"Whether the server tries this image for the first time, and goes back to the one before unless it proves itself"`
	// Chosen says that someone picked the image in the stick's menu.
	Chosen bool `json:"chosen,omitempty" doc:"Whether someone picked this image in the menu the stick starts with, so that the next start uses the other one"`
	// Previous is the image to go back to, and Failed the last one the
	// stick tried, if it didn't work.
	Previous string `json:"previous,omitempty" doc:"The image the server can go back to"`
	Failed   string `json:"failed,omitempty" doc:"The last image the stick tried, if the server gave up on it"`
	Pool     *Pool  `json:"pool,omitempty" doc:"The pool with its data"`
	// Degraded says the pool runs without one of its disks.
	Degraded bool `json:"degraded,omitempty" doc:"Whether the data pool runs without one of its disks"`
	// Problem says why the pool can't be used, in the words of the program
	// that tried.
	Problem string `json:"problem,omitempty" doc:"Why the data pool can't be used, when its disks are there"`
	// MoveProblem says why the data didn't move to the pool that was chosen
	// since the start. It stayed where it was.
	MoveProblem string `json:"moveProblem,omitempty" doc:"Why the server's data didn't move to the pool chosen last; it stayed where it was"`
	// Restored says that a new server got its panel's settings back, so
	// they ask for more than it can set up in its memory.
	Restored bool `json:"restored,omitempty" doc:"Whether the panel's settings on this new server are those of another one, brought back; nothing but its pools is set up until its data has a place"`
}

// stateFile has the State. Anyone on the server may read it, and the
// machine's facts take the server's phase and its data pool from it.
const stateFile = system.StickStateFile

// damagedFile is there when the stick has settings that the boot script
// couldn't use.
const damagedFile = RunDir + "/damaged"

// errSettings says a server has been set up, and nobody can tell how.
var errSettings = errors.New("the settings on the USB stick are damaged")

// rootDir is another way to the system's own files in memory, which the
// folders on the data pool cover.
const rootDir = RunDir + "/root"

// ReadState returns what the start found, and false on a server that was
// installed to a disk.
func ReadState(ctx context.Context, files system.Files) (State, bool, error) {
	var st State
	data, err := files.ReadFile(ctx, stateFile, 1<<20)
	if errors.Is(err, system.ErrNotFound) {
		return st, false, nil
	}
	if err != nil {
		return st, false, err
	}
	st, err = ParseState(data)
	return st, err == nil, err
}

// ParseState reads what system.StickStateFile says.
func ParseState(data []byte) (State, error) {
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return st, fmt.Errorf("reading what the start found: %w", err)
	}
	return st, nil
}

func writeState(ctx context.Context, files system.Files, st State) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := mkdirAll(ctx, files, RunDir); err != nil {
		return err
	}
	return files.WriteFile(ctx, stateFile, append(data, '\n'), 0o644, system.Owner{})
}

// Start readies a server that runs from a stick, before any service starts:
// it brings the pool with the server's data up, puts the data's folders in
// their places and gives the server its users and groups.
//
// A server whose data pool isn't there, or can't be used, starts without
// it, so that the panel can say what is wrong and its administrator can
// still sign in over SSH. The error is nil only for a pool that isn't there.
func Start(ctx context.Context, sys *system.Backend, cmdline string, wait time.Duration, log func(string)) (State, error) {
	stick, ok := system.StickFromCmdline(cmdline)
	if !ok {
		return State{}, errors.New("this server didn't start from a Racksail USB stick")
	}
	st := State{Phase: PhaseNew, Stick: stick.UUID, Image: stick.Image}
	if err := readStarted(ctx, sys.Files, &st); err != nil {
		log("reading which image the stick tries: " + err.Error())
	}
	// Should this start be cut off, the server still must not come up as a
	// new one. A really new one has no settings.
	if setUp(ctx, sys) {
		unfinished := st
		unfinished.Phase, unfinished.Problem = PhaseWaiting, "the server's start from its USB stick didn't finish"
		if err := writeState(ctx, sys.Files, unfinished); err != nil {
			return unfinished, err
		}
	}
	if err := tune(ctx, sys); err != nil {
		log("setting the kernel up: " + err.Error())
	}
	if st.Has(LayerZFS) {
		// The panel brings pools in, which Debian's units would do before it
		// with the module. Where Secure Boot is on, someone may have to
		// enroll the server's key first.
		if _, err := run(ctx, sys, progModprobe, "zfs"); err != nil {
			log("loading the ZFS module: " + err.Error())
		}
	}
	if err := guardPools(ctx, sys); err != nil {
		log("keeping the folder of the pools out of the system's memory: " + err.Error())
	}
	err := start(ctx, sys, &st, wait, log)
	if errors.Is(err, errNotTold) {
		if err = tellStick(ctx, sys, st); err == nil {
			err = ErrStartAgain
		}
	}
	if err != nil {
		// Whatever it is, this server has been set up before, so it must
		// not come up as a new one.
		st.Phase = PhaseWaiting
		if !errors.Is(err, errMissing) {
			st.Problem = err.Error()
		}
		// Without its data the server has no other Racksail to go back to.
		// An image that it tries may be what is wrong, so that one goes.
		if !st.Trial {
			_ = removeAll(ctx, sys.Files, ProvingFile)
		}
	}
	if errors.Is(err, errMissing) {
		err = nil
	}
	return st, errors.Join(err, writeState(ctx, sys.Files, st))
}

// The boot script's copies of what GRUB went by and wrote.
const (
	startedChoice = RunDir + "/image.cfg"
	startedTrial  = RunDir + "/grubenv"
	startedLayers = RunDir + "/layers.list"
)

// readStarted finds out why the stick started the image that runs.
func readStarted(ctx context.Context, files system.Files, st *State) error {
	layers, err := files.ReadFile(ctx, startedLayers, 64<<10)
	if err != nil {
		return err
	}
	raw, err := files.ReadFile(ctx, startedChoice, 64<<10)
	if err != nil {
		return err
	}
	choice, err := ParseChoice(raw)
	if err != nil {
		return err
	}
	if raw, err = files.ReadFile(ctx, startedTrial, 64<<10); err != nil {
		return err
	}
	st.Started(layers, choice, ParseTrial(raw))
	if !st.Trial {
		return nil
	}
	// The boot script has done so too, should the start not get here.
	return files.WriteFile(ctx, ProvingFile, nil, 0o644, system.Owner{})
}

// Started fills in what the image that runs is made of, from its list of
// layers, and why the stick started it, from what GRUB went by and wrote:
// since it is the one to start, as a trial, after another that failed, or
// since someone picked it.
func (st *State) Started(layers []byte, choice Choice, trial Trial) {
	for line := range strings.Lines(string(layers)) {
		if f := strings.Fields(line); len(f) == 2 && layerNamePattern.MatchString(f[1]) {
			st.Layers = append(st.Layers, f[1])
		}
	}
	st.Trial = trial.Trying != "" && trial.Trying == st.Image && trial.Tried == st.Image
	st.Previous, st.Failed = choice.Previous, trial.Failed
	if st.Image != choice.Image {
		st.Chosen, st.Previous = !st.Trial, choice.Image
	}
}

// Has reports whether the running image has a layer of a kind.
func (st State) Has(kind string) bool {
	return slices.ContainsFunc(st.Layers, func(name string) bool { return strings.HasPrefix(name, kind+"-") })
}

// ErrStartAgain says that the server has to start once more, into the image
// the stick knows about now.
var ErrStartAgain = errors.New("the server starts again into the image that works")

// tellStick says to the stick what it missed while it was pulled out: the
// image GRUB took for one that fails is the one to start.
func tellStick(ctx context.Context, sys *system.Backend, st State) error {
	stick, err := Open(sys, st.Stick)
	if err != nil {
		return err
	}
	return stick.Keep(ctx, st.Failed)
}

// leaveTrial has the stick give up on the image it tries now.
func leaveTrial(ctx context.Context, sys *system.Backend, st State) error {
	stick, err := Open(sys, st.Stick)
	if err != nil {
		return err
	}
	return stick.Leave(ctx, st.Image)
}

// setUp reports whether the stick brought settings, readable or not.
func setUp(ctx context.Context, sys *system.Backend) bool {
	return slices.ContainsFunc([]string{ConfigFile, damagedFile}, func(p string) bool {
		_, err := sys.Files.Stat(ctx, p)
		return err == nil
	})
}

func start(ctx context.Context, sys *system.Backend, st *State, wait time.Duration, log func(string)) error {
	raw, err := sys.Files.ReadFile(ctx, ConfigFile, maxSettings)
	if errors.Is(err, system.ErrNotFound) {
		if setUp(ctx, sys) {
			return errSettings
		}
		return nil
	}
	if err != nil {
		return err
	}
	cfg, err := ParseConfig(raw)
	if err != nil {
		return err
	}
	kept, err := readAccounts(ctx, sys.Files, accountsDir)
	if err != nil {
		return err
	}
	if cfg.Pool == nil {
		return giveKept(ctx, sys, kept, log)
	}
	st.Pool = cfg.Pool
	err = findPool(ctx, sys, st, wait, log)
	if err == nil {
		err = openData(ctx, sys, *cfg.Pool, inUse)
	}
	if err == nil {
		err = place(ctx, sys, kept, st.Image, log)
	}
	if err == nil {
		err = settle(ctx, sys, st, log)
	}
	if err != nil {
		log("starting without the data pool " + cfg.Pool.Name + ": " + err.Error())
		letGo(ctx, sys)
		return errors.Join(err, giveKept(ctx, sys, kept, log))
	}
	st.Phase = PhaseReady
	return nil
}

// findPool brings the pool with the server's data up, which may take its
// disks a while.
func findPool(ctx context.Context, sys *system.Backend, st *State, wait time.Duration, log func(string)) (err error) {
	if st.Pool.Type == PoolZFS && !st.Has(LayerZFS) {
		return fmt.Errorf("starting with the image %s: %w", st.Image, ErrNoZFS)
	}
	for range poolTries {
		if st.Degraded, err = openPool(ctx, sys, *st.Pool, inUse, wait); !errors.Is(err, errMissing) {
			break
		}
		log("the data pool " + st.Pool.Name + " isn't there yet")
	}
	return err
}

// giveKept gives a server that has only what the stick keeps its
// administrator, and the panel its certificate, whose user may have another
// number in this image.
func giveKept(ctx context.Context, sys *system.Backend, kept Accounts, log func(string)) error {
	if err := giveAccounts(ctx, sys, kept, log); err != nil {
		return err
	}
	if _, err := sys.Files.Stat(ctx, panelCertDir); err != nil {
		return nil
	}
	panel := system.Owner{User: "racksail", Group: "racksail"}
	errs := []error{sys.Files.Chmod(ctx, panelCertDir, 0o700), sys.Files.Chown(ctx, panelCertDir, panel)}
	for _, p := range []string{panelCert, panelKey} {
		if err := sys.Files.Chown(ctx, p, panel); err != nil && !errors.Is(err, system.ErrNotFound) {
			errs = append(errs, err)
		}
	}
	// Without it, the panel makes another one.
	if err := errors.Join(errs...); err != nil {
		log("giving the panel its certificate: " + err.Error())
	}
	return nil
}

// guardPools puts an almost empty file system where the pools are mounted.
// While one of them isn't, what is written to its folder would go to the
// server's memory until that is full. This way it fails at once.
func guardPools(ctx context.Context, sys *system.Backend) error {
	if err := mkdirAll(ctx, sys.Files, system.DataDisksDir); err != nil {
		return err
	}
	return sys.Mounts.Mount(ctx, system.Mount{
		Source: "racksail-pools", Target: system.DataDisksDir, FSType: "tmpfs",
		Options: []string{"size=64k", "mode=0755", "nosuid", "nodev"},
	})
}

// letGo unmounts what a start that failed had mounted already, so that
// nothing writes to half of the server's data.
func letGo(ctx context.Context, sys *system.Backend) {
	ctx = context.WithoutCancel(ctx)
	mounts, err := sys.Mounts.List(ctx)
	if err != nil {
		return
	}
	for _, m := range slices.Backward(mounts) {
		ours := slices.Contains([]string{PoolDir, DataDir, rootDir, programFile}, m.Target) || slices.Contains(imageFolders, m.Target) ||
			slices.ContainsFunc(folders, func(f folder) bool { return f.Path == m.Target })
		if ours {
			_ = sys.Mounts.Unmount(ctx, m.Target)
		}
	}
}

// place gives the server its users and puts the folders of its data, which
// is mounted at DataDir, in their places.
func place(ctx context.Context, sys *system.Backend, kept Accounts, image string, log func(string)) error {
	// The system's own files stay within reach, where what is mounted over
	// them doesn't show.
	if err := openRoot(ctx, sys); err != nil {
		return err
	}
	if err := catchUp(ctx, sys, DataDir); err != nil {
		log("reading the settings on the data pool: " + err.Error())
	}
	accounts, err := readAccounts(ctx, sys.Files, path.Join(DataDir, accountsName))
	if err != nil {
		return err
	}
	if len(accounts.Passwd) == 0 {
		accounts = kept
	}
	if err := giveAccounts(ctx, sys, accounts, log); err != nil {
		return err
	}
	if err := fillFolders(ctx, sys, rootDir, DataDir); err != nil {
		return err
	}
	seen, err := sys.Files.ReadFile(ctx, path.Join(DataDir, seenName), 256)
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return err
	}
	if strings.TrimSpace(string(seen)) != image {
		if err := addNew(ctx, sys, rootDir, DataDir); err != nil {
			return err
		}
	}
	if err := mountFolders(ctx, sys, DataDir, rootDir); err != nil {
		return err
	}
	if err := keepAccounts(ctx, sys, DataDir); err != nil {
		return err
	}
	return sys.Files.WriteFile(ctx, path.Join(DataDir, seenName), []byte(image+"\n"), 0o644, system.Owner{})
}

// giveAccounts merges the server's users and groups with the image's.
func giveAccounts(ctx context.Context, sys *system.Backend, server Accounts, log func(string)) error {
	image, err := readAccounts(ctx, sys.Files, "")
	if err != nil {
		return err
	}
	merged, moved, err := MergeAccounts(server, image)
	if err != nil {
		return fmt.Errorf("putting the server's users and the image's together: %w", err)
	}
	for _, f := range accountFiles {
		data := *f.of(&merged)
		if bytes.Equal(data, *f.of(&image)) {
			continue
		}
		if err := sys.Files.WriteFile(ctx, f.Path, data, fileMode(f.Mode), system.Owner{User: "root", Group: f.Group}); err != nil {
			return err
		}
	}
	if moved.Empty() {
		return nil
	}
	n, err := giveFiles(ctx, sys, moved)
	if err != nil {
		return fmt.Errorf("giving the image's files to their users: %w", err)
	}
	log(fmt.Sprintf("%d files of the image now belong to their users' numbers on this server", n))
	return nil
}

// giveFiles gives the image's files whose owners have other numbers on this
// server to them.
func giveFiles(ctx context.Context, sys *system.Backend, moved Moved) (int, error) {
	args := []string{"/", "-xdev", "("}
	for i, id := range sortedIDs(moved.Users) {
		if i > 0 {
			args = append(args, "-o")
		}
		args = append(args, "-uid", strconv.Itoa(id))
	}
	for i, id := range sortedIDs(moved.Groups) {
		if i > 0 || len(moved.Users) > 0 {
			args = append(args, "-o")
		}
		args = append(args, "-gid", strconv.Itoa(id))
	}
	out, err := sys.Exec.Run(ctx, system.Command{Path: progFind, Args: append(args, ")", "-printf", `%U %G %m %y %p\0`), MaxOutput: 64 << 20})
	if err != nil {
		return 0, err
	}
	n := 0
	for rec := range strings.SplitSeq(string(out.Stdout), "\x00") {
		f := strings.SplitN(rec, " ", 5)
		if len(f) != 5 {
			continue
		}
		uid, err1 := strconv.Atoi(f[0])
		gid, err2 := strconv.Atoi(f[1])
		mode, err3 := strconv.ParseUint(f[2], 8, 32)
		if err := errors.Join(err1, err2, err3); err != nil {
			return n, err
		}
		owner := system.Owner{User: moved.Users[uid], Group: moved.Groups[gid]}
		if owner.User == "" || owner.Group == "" {
			info, err := sys.Files.Stat(ctx, f[4])
			if err != nil {
				return n, err
			}
			if owner.User == "" {
				owner.User = info.Owner
			}
			if owner.Group == "" {
				owner.Group = info.Group
			}
		}
		if err := sys.Files.Chown(ctx, f[4], owner); err != nil {
			return n, err
		}
		// The kernel takes these bits away from a file that changes hands,
		// and Files gives none to a file. Without them, sites can't hand
		// Postfix their mail.
		if mode&0o6000 != 0 && f[3] == "f" {
			if _, err := run(ctx, sys, progChmod, "--", f[2], f[4]); err != nil {
				return n, err
			}
		}
		n++
	}
	return n, nil
}

func sortedIDs(m map[int]string) []int {
	out := make([]int, 0, len(m))
	for id := range m {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// fileMode turns a mode as chmod takes it into Go's.
func fileMode(m uint32) fs.FileMode {
	out := fs.FileMode(m).Perm()
	if m&0o4000 != 0 {
		out |= fs.ModeSetuid
	}
	if m&0o2000 != 0 {
		out |= fs.ModeSetgid
	}
	if m&0o1000 != 0 {
		out |= fs.ModeSticky
	}
	return out
}

// tune writes the kernel settings that depend on the server's memory, which
// the image can't know. The boot script limits what ZFS takes of it.
func tune(ctx context.Context, sys *system.Backend) error {
	data, err := sys.Files.ReadFile(ctx, "/proc/meminfo", 64<<10)
	if err != nil {
		return err
	}
	var total int64
	for line := range strings.Lines(string(data)) {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "MemTotal:" {
			kb, err := strconv.ParseInt(f[1], 10, 64)
			if err != nil {
				return err
			}
			total = kb << 10
		}
	}
	conf, err := system.RenderSysctl(system.KernelDefaults(total, true))
	if err != nil {
		return err
	}
	return sys.Files.WriteFile(ctx, system.KernelSysctlFile, conf, 0o644, system.Owner{})
}
