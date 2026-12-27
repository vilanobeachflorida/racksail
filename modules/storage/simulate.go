package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The simulated server runs SnapRAID as this: a sync writes the parity
// and content files, a status says whether they are there, and a scrub or
// a fix finds nothing wrong, but for the blocks a test marks damaged in
// the content files, as markDamaged does. As SnapRAID does, every run
// refuses to start while the content files list a data disk the
// configuration no longer has. A file on a data disk whose name ends in
// .part is one that is being downloaded: a sync leaves it out, as it does
// one that changes while it runs. It reads the first content file there
// is, and stops when a test damaged that one, as damageLists does.
// SnapRAID's runs take their pool's lock first, which the simulator,
// running one program at a time, always finds free, and syncs, scrubs,
// fixes and repairs go through racksail parity-run.
func init() {
	sim.RegisterProgram("/usr/bin/snapraid", simulateSnapraid)
	sim.RegisterCommand("parity-run", simulateParityRun)
	sim.RegisterProgram("/usr/bin/flock", simulateFlock)
	sim.RegisterProgram("/usr/bin/find", simulateFind)
}

// moverFind is what the mover runs find with after a cache's directory:
// it removes the directories below it that are empty, as those the files
// it moved leave.
var moverFind = []string{"-xdev", "-mindepth", "1", "-type", "d", "-empty", "-delete"}

// simulateFind runs the mover's find, removing the empty directories below
// a cache's directory, deepest first, so one that held only empty ones
// goes too. The simulator runs no other find.
func simulateFind(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if len(cmd.Args) != len(moverFind)+1 || !slices.Equal(cmd.Args[1:], moverFind) {
		return system.Output{}, &system.ExitError{Program: "find", ExitCode: 1, Stderr: "find: the simulator runs only the mover's removal of empty directories"}
	}
	files := m.Backend().Files
	var prune func(dir string) (bool, error)
	prune = func(dir string) (bool, error) {
		entries, err := files.ReadDir(ctx, dir)
		if err != nil {
			return false, err
		}
		empty := true
		for _, e := range entries {
			if !e.IsDir() {
				empty = false
				continue
			}
			gone, err := prune(e.Path)
			if err != nil {
				return false, err
			}
			if !gone {
				empty = false
				continue
			}
			if err := files.Remove(ctx, e.Path); err != nil {
				return false, err
			}
		}
		return empty, nil
	}
	if _, err := prune(cmd.Args[0]); err != nil {
		return system.Output{}, &system.ExitError{Program: "find", ExitCode: 1, Stderr: "find: " + err.Error()}
	}
	return system.Output{}, nil
}

// simulateFlock runs the command after the lock file, as flock does once
// it holds the lock.
func simulateFlock(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	args := cmd.Args
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		args = args[1:]
	}
	if len(args) < 2 {
		return system.Output{}, &system.ExitError{Program: "flock", ExitCode: 64, Stderr: "flock: not enough arguments"}
	}
	return m.Backend().Exec.Run(ctx, system.Command{Path: args[1], Args: args[2:]})
}

// simulateParityRun runs the sync, scrub, fix or repair racksail
// parity-run was given: its first argument is the command itself, then
// --lock, the pool's name, two dashes and what SnapRAID is to do. As the
// real one, it ends a sync, a scrub or a repair at once, as told to stop,
// while the agent notes one of the pool's disks held for a rebuild, checks
// which files hold the blocks a sync or a scrub marked bad, and notes
// that and how a repair went where the agent reads it. It goes on with a
// content file that is whole when SnapRAID can't read the first, and a
// sync that comes to its end takes away the note that the parity is being
// built from scratch.
func simulateParityRun(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	args := slices.DeleteFunc(slices.Clone(cmd.Args[1:]), func(a string) bool { return a == "--lock" })
	if len(args) < 3 || args[1] != "--" {
		return system.Output{}, &system.ExitError{Program: "racksail", ExitCode: 1, Stderr: "racksail: parity-run needs a pool and what to do"}
	}
	pool, what := args[0], args[2:]
	repair := len(what) == 1 && what[0] == "repair"
	first := what
	if repair {
		first = []string{"fix", "-e"}
	}
	if _, err := system.SnapraidRun(pool, first); err != nil {
		return system.Output{}, &system.ExitError{Program: "racksail", ExitCode: 1, Stderr: "racksail: " + err.Error()}
	}
	files := m.Backend().Files
	if what[0] != "fix" {
		if raw, err := files.ReadFile(ctx, system.SnapraidRebuildPath(pool), 4096); err == nil && len(system.ParseSnapraidRebuild(raw)) > 0 {
			return system.Output{ExitCode: system.SnapraidStopped, Stderr: []byte("Not running: one of the pool's disks is being rebuilt from parity.\n")},
				&system.ExitError{Program: "racksail", ExitCode: system.SnapraidStopped}
		}
	}
	var said bytes.Buffer
	var out system.Output // What SnapRAID's last run put out.
	unreadable := false
	whole := system.OnWholeContent(func(args []string) (system.SnapraidLog, int, error) {
		c, err := system.SnapraidRun(pool, args)
		if err != nil {
			return system.SnapraidLog{}, 0, err
		}
		out, err = m.Backend().Exec.Run(ctx, c)
		var exit *system.ExitError
		if err != nil && !errors.As(err, &exit) {
			return system.SnapraidLog{}, 0, err
		}
		log, err := system.ReadSnapraidLog(bytes.NewReader(out.Stderr), &said)
		return log, out.ExitCode, err
	}, func() (int, bool, error) {
		cfg, err := readSnapraidConfig(ctx, files, system.SnapraidConfigPath(pool))
		if err != nil {
			return 0, false, err
		}
		return system.SkipDamagedContent(cfg.content, func(file string) (bool, error) {
			raw, err := files.ReadFile(ctx, file, 1<<20)
			return err == nil && !simDamaged(raw), err
		}, func(file string) error { return files.Remove(ctx, file) }, &said)
	}, &said)
	runner := func(args []string) (system.SnapraidLog, int, error) {
		log, code, err := whole(args)
		note := system.SnapraidNotesDir(pool) + "/" + system.SnapraidUnreadableNote
		if unreadable = err == nil && log.Unreadable; unreadable {
			_ = files.WriteFile(ctx, note, nil, 0o600, system.Owner{})
		} else if err == nil && code == 0 {
			_ = files.Remove(ctx, note)
		}
		return log, code, err
	}
	ended := func(code int) (system.Output, error) {
		if unreadable {
			code = system.SnapraidUnreadable
		}
		if code == 0 {
			return system.Output{Stdout: out.Stdout, Stderr: said.Bytes()}, nil
		}
		return system.Output{ExitCode: code, Stdout: out.Stdout, Stderr: said.Bytes()}, &system.ExitError{Program: "racksail", ExitCode: code}
	}
	if repair {
		rep, damage, err := system.RepairSnapraid(runner, time.Now)
		if err != nil {
			return system.Output{}, err
		}
		noteSim(ctx, m, pool, system.SnapraidRepairNote, rep)
		if damage != nil {
			noteSim(ctx, m, pool, system.SnapraidDamageNote, *damage)
		}
		return ended(rep.Exit())
	}
	log, code, err := runner(what)
	if err != nil {
		return out, err
	}
	switch {
	case what[0] == "fix" && log.Stopped:
		code = system.SnapraidStopped
	case what[0] != "fix" && log.OnlyChanges():
		code = 0
	case what[0] != "fix" && !log.Stopped && log.Bad() > 0:
		ran := out
		if damage, err := system.CheckSnapraidDamage(runner, time.Now()); err == nil && damage != nil {
			noteSim(ctx, m, pool, system.SnapraidDamageNote, *damage)
		}
		out = ran
	}
	if what[0] == "sync" {
		switch {
		case code == 0 && !unreadable:
			_ = files.Remove(ctx, system.SnapraidNotesDir(pool)+"/"+system.SnapraidBuildNote)
			_ = files.Remove(ctx, system.SnapraidNotesDir(pool)+"/"+system.SnapraidFailedNote)
		case unreadable:
			noteSim(ctx, m, pool, system.SnapraidFailedNote, system.SnapraidFailure{Exit: system.SnapraidUnreadable})
		case code != system.SnapraidStopped:
			noteSim(ctx, m, pool, system.SnapraidFailedNote, system.SnapraidFailure{Exit: code})
		}
	}
	return ended(code)
}

// noteSim writes one of a pool's notes where the agent reads it, as
// parity-run does, when the agent made the directory for them.
func noteSim(ctx context.Context, m *sim.Machine, pool, name string, note any) {
	if data, err := system.FormatSnapraidNote(note); err == nil {
		_ = m.Backend().Files.WriteFile(ctx, system.SnapraidNotesDir(pool)+"/"+name, data, 0o600, system.Owner{})
	}
}

// snapraidFiles are what a configuration names.
type snapraidFiles struct {
	parity, content, data []string
	// names are the data disks' names, in the order of data.
	names []string
}

func readSnapraidConfig(ctx context.Context, files system.Files, path string) (snapraidFiles, error) {
	raw, err := files.ReadFile(ctx, path, 1<<20)
	if err != nil {
		return snapraidFiles{}, err
	}
	var out snapraidFiles
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) == 2 && strings.HasSuffix(f[0], "parity"):
			out.parity = append(out.parity, f[1])
		case len(f) == 2 && f[0] == "content":
			out.content = append(out.content, f[1])
		case len(f) == 3 && f[0] == "data":
			out.data = append(out.data, strings.TrimSuffix(f[2], "/"))
			out.names = append(out.names, f[1])
		}
	}
	return out, nil
}

func simulateSnapraid(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	conf, command := "/etc/snapraid.conf", ""
	var opts []string
	for i := 0; i < len(cmd.Args); i++ {
		switch a := cmd.Args[i]; {
		case a == "--conf" || a == "-c":
			if i+1 < len(cmd.Args) {
				conf = cmd.Args[i+1]
				i++
			}
		case a == "--log":
			i++
		case command == "" && !strings.HasPrefix(a, "-"):
			command = a
		default:
			opts = append(opts, a)
		}
	}
	files := m.Backend().Files
	cfg, err := readSnapraidConfig(ctx, files, conf)
	if err != nil {
		return system.Output{ExitCode: 1, Stderr: []byte(fmt.Sprintf("Error opening the configuration file '%s'\n", conf))}, nil
	}
	// SnapRAID reads what it knows from the first content file it finds,
	// as one a new disk is to hold, and a sync writes them all.
	synced, found := len(cfg.content) > 0, false
	for _, c := range cfg.content {
		if _, err := files.Stat(ctx, c); err != nil {
			synced = false
		} else {
			found = true
		}
	}
	var left, read bool
	var marks []simMark
	for _, c := range cfg.content {
		raw, err := files.ReadFile(ctx, c, 1<<20)
		if err != nil {
			continue
		}
		if !read {
			if simDamaged(raw) {
				return system.Output{ExitCode: 1, Stderr: []byte(fmt.Sprintf("CRC mismatch in '%s'\nThe content file is damaged! Please use an alternate copy.\n", c))}, nil
			}
			marks, read = parseSimMarks(raw), true
		}
		for _, line := range strings.Split(string(raw), "\n") {
			left = left || line == simLeftOut
			if name, ok := strings.CutPrefix(line, "disk "); ok && !slices.Contains(cfg.names, name) {
				return system.Output{ExitCode: 1, Stderr: []byte(fmt.Sprintf("Disk '%s' with uuid '%s' not present in the configuration file!\n"+
					"If you have removed it from the configuration file, please restore it\n", name, simDiskUUID(name)))}, nil
			}
		}
	}
	switch command {
	case "sync":
		var size int
		var growing []string
		for i, d := range cfg.data {
			entries, err := files.ReadDir(ctx, d)
			if err == nil {
				size = max(size, len(entries))
			}
			for _, e := range entries {
				if strings.HasSuffix(e.Path, ".part") {
					growing = append(growing, cfg.names[i]+":"+path.Base(e.Path))
				}
			}
		}
		for _, p := range cfg.parity {
			if err := files.WriteFile(ctx, p, []byte(strings.Repeat("p", 64*(size+1))), 0o600, system.Owner{}); err != nil {
				return system.Output{ExitCode: 1, Stderr: []byte(err.Error() + "\n")}, nil
			}
		}
		stamp := []byte("synced " + time.Now().UTC().Format(time.RFC3339) + "\n")
		for _, name := range cfg.names {
			stamp = append(stamp, "disk "+name+"\n"...)
		}
		if len(growing) > 0 {
			stamp = append(stamp, simLeftOut+"\n"...)
		}
		// A sync leaves the marks of damaged blocks as they are, but for
		// those of files that went, as one a repair renamed: the sync
		// takes them for deleted, so their blocks are no longer any file's.
		for _, k := range marks {
			if i := slices.Index(cfg.names, k.disk); i >= 0 {
				if _, err := files.Stat(ctx, cfg.data[i]+"/"+k.path); err == nil {
					stamp = append(stamp, k.String()+"\n"...)
				}
			}
		}
		for _, c := range cfg.content {
			if err := files.WriteFile(ctx, c, stamp, 0o600, system.Owner{}); err != nil {
				return system.Output{ExitCode: 1, Stderr: []byte(err.Error() + "\n")}, nil
			}
		}
		out := "Self test...\nLoading state from content files...\nSyncing...\n"
		if len(growing) == 0 {
			return system.Output{Stdout: []byte(out + "Everything OK\n")}, nil
		}
		var log strings.Builder
		for i, f := range growing {
			fmt.Fprintf(&log, "error:%d:%s: Unexpected attribute change\n", i, f)
		}
		fmt.Fprintf(&log, "WARNING! Unexpected file errors!\nsummary:error_file:%d\nsummary:error_io:0\nsummary:error_data:0\nsummary:exit:error\n", len(growing))
		return system.Output{ExitCode: 1, Stdout: fmt.Appendf(nil, "%s%8d file errors\n", out, len(growing)), Stderr: []byte(log.String())}, nil
	case "status":
		if !synced {
			// Before the first sync SnapRAID takes the array for empty,
			// and ends well.
			return system.Output{Stdout: []byte("Self test...\nNo content file found. Assuming empty.\nSnapRAID status report:\nWARNING! Free space info will be valid after the first sync.\nThe array is empty.\n")}, nil
		}
		errs := "No error detected.\n"
		if len(marks) > 0 {
			blocks := make([]string, len(marks))
			for i := range marks {
				blocks[i] = fmt.Sprint(i)
			}
			errs = fmt.Sprintf("DANGER! In the array there are %d errors!\n\nThey are from block 0 to %d, specifically at blocks: %s\n\n"+
				"To fix them use the command 'snapraid -e fix'.\nThe errors will disappear from the 'status' at the next 'scrub' command.\n", len(marks), len(marks)-1, strings.Join(blocks, " "))
		}
		if left {
			return system.Output{Stdout: []byte("Loading state from content files...\nWARNING! The array is NOT fully synced.\nYou have a sync in progress at 99%.\n" + errs)}, nil
		}
		return system.Output{Stdout: []byte("Loading state from content files...\nThe oldest block was scrubbed 0 days ago, the median 0, the newest 0.\nNo sync is in progress.\n0% of the array is not scrubbed.\n" + errs)}, nil
	case "scrub", "fix", "check":
		if !found {
			return system.Output{ExitCode: 1, Stderr: []byte("No content file found. Run a sync first.\n")}, nil
		}
		if len(marks) > 0 && (command != "fix" || slices.Contains(opts, "-e")) {
			return simulateDamage(ctx, files, cfg, command, marks)
		}
		return system.Output{Stdout: []byte("Loading state from content files...\nEverything OK\n")}, nil
	case "diff":
		return system.Output{Stdout: []byte("No differences\n")}, nil
	}
	return system.Output{}, errors.New("snapraid: the simulator doesn't know " + command)
}

// simDamage is what a test writes at the end of a content file to damage
// it.
const simDamage = "a flipped bit\n"

func simDamaged(content []byte) bool { return bytes.HasSuffix(content, []byte(simDamage)) }

// simLeftOut marks the content files of a sync that left out files that
// changed while it ran.
const simLeftOut = "left out"

// simDiskUUID stands in for the filesystem UUID SnapRAID records of a data
// disk.
func simDiskUUID(name string) string {
	return fmt.Sprintf("%08x-0000-4000-8000-000000000000", len(name)*2654435761%(1<<32))
}

// simMark is a block a test marked damaged in a pool's content files, as
// SnapRAID marks those a scrub finds damaged: the file it is a block of,
// by its disk and path, whether the parity can give it back, and whether a
// fix rewrote it, which the next scrub finds whole and takes the mark off.
type simMark struct {
	disk, path  string
	lost, fixed bool
}

// String is the mark as the content files keep it.
func (k simMark) String() string {
	state, end := "bad", ""
	if k.fixed {
		state = "fixed"
	}
	if k.lost {
		end = "\tlost"
	}
	return state + "\t" + k.disk + "\t" + k.path + end
}

func parseSimMarks(raw []byte) []simMark {
	var out []simMark
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 3 || f[0] != "bad" && f[0] != "fixed" {
			continue
		}
		out = append(out, simMark{disk: f[1], path: f[2], fixed: f[0] == "fixed", lost: len(f) > 3 && f[3] == "lost"})
	}
	return out
}

// writeSimMarks keeps the marks of damaged blocks in every content file.
func writeSimMarks(ctx context.Context, files system.Files, cfg snapraidFiles, marks []simMark) error {
	for _, c := range cfg.content {
		raw, err := files.ReadFile(ctx, c, 1<<20)
		if err != nil {
			continue
		}
		var kept []string
		for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
			if f := strings.Split(line, "\t"); len(f) < 3 || f[0] != "bad" && f[0] != "fixed" {
				kept = append(kept, line)
			}
		}
		for _, k := range marks {
			kept = append(kept, k.String())
		}
		if err := files.WriteFile(ctx, c, []byte(strings.Join(kept, "\n")+"\n"), 0o600, system.Owner{}); err != nil {
			return err
		}
	}
	return nil
}

// simEscape escapes a file's name in SnapRAID's log as SnapRAID does.
var simEscape = strings.NewReplacer(`\`, `\\`, ":", `\d`)

// simulateDamage runs a scrub, a check or a fix -e over the blocks marked
// damaged. Every scrub checks them, as SnapRAID's does, and takes the mark
// off those a fix rewrote; one whose file is gone, as a fix renames one it
// can't give back, is a file error, and keeps its mark. A check names the
// files of those not rewritten, and a fix rewrites those the parity can
// give back and renames the files of the others, adding .unrecoverable.
func simulateDamage(ctx context.Context, files system.Files, cfg snapraidFiles, command string, marks []simMark) (system.Output, error) {
	where := func(k simMark) string {
		if i := slices.Index(cfg.names, k.disk); i >= 0 {
			return cfg.data[i] + "/" + k.path
		}
		return ""
	}
	there := func(k simMark) bool {
		_, err := files.Stat(ctx, where(k))
		return err == nil
	}
	var log strings.Builder
	code := 0
	switch command {
	case "scrub":
		var kept []simMark
		data, gone := 0, 0
		for i, k := range marks {
			switch {
			case k.fixed:
				continue
			case !there(k):
				fmt.Fprintf(&log, "error:%d:%s:%s: Open error. No such file or directory\n", i, k.disk, simEscape.Replace(k.path))
				gone++
			default:
				fmt.Fprintf(&log, "error:%d:%s:%s: Data error at position 0, diff bits 64/128\n", i, k.disk, simEscape.Replace(k.path))
				data++
			}
			kept = append(kept, k)
		}
		if err := writeSimMarks(ctx, files, cfg, kept); err != nil {
			return system.Output{ExitCode: 1, Stderr: []byte(err.Error() + "\n")}, nil
		}
		exit := "ok"
		if data+gone > 0 {
			exit, code = "error", 1
		}
		fmt.Fprintf(&log, "summary:error_file:%d\nsummary:error_io:0\nsummary:error_data:%d\nsummary:exit:%s\n", gone, data, exit)
	case "check":
		n := 0
		for i, k := range marks {
			if k.fixed {
				continue
			}
			if there(k) {
				fmt.Fprintf(&log, "error:%d:%s:%s: Data error at position 0, diff bits 64/128\n", i, k.disk, simEscape.Replace(k.path))
			} else {
				fmt.Fprintf(&log, "error:%d:%s:%s: Open error at position 0\n", i, k.disk, simEscape.Replace(k.path))
			}
			fmt.Fprintf(&log, "status:damaged:%s:%s\n", k.disk, simEscape.Replace(k.path))
			n++
		}
		exit := "ok"
		if n > 0 {
			exit, code = "error", 1
		}
		fmt.Fprintf(&log, "summary:error:%d\nsummary:exit:%s\n", n, exit)
	case "fix":
		recovered, lost := 0, 0
		for i := range marks {
			k := &marks[i]
			switch {
			case k.fixed:
			case k.lost:
				if there(*k) {
					if err := files.Rename(ctx, where(*k), where(*k)+".unrecoverable"); err != nil {
						return system.Output{ExitCode: 1, Stderr: []byte(err.Error() + "\n")}, nil
					}
				}
				fmt.Fprintf(&log, "unrecoverable:%d:%s:%s: Unrecoverable error at position 0\nstatus:unrecoverable:%s:%s\n", i, k.disk, simEscape.Replace(k.path), k.disk, simEscape.Replace(k.path))
				lost++
			default:
				fmt.Fprintf(&log, "fixed:%d:%s:%s: Fixed data error at position 0\nstatus:recovered:%s:%s\n", i, k.disk, simEscape.Replace(k.path), k.disk, simEscape.Replace(k.path))
				k.fixed = true
				recovered++
			}
		}
		if err := writeSimMarks(ctx, files, cfg, marks); err != nil {
			return system.Output{ExitCode: 1, Stderr: []byte(err.Error() + "\n")}, nil
		}
		exit := "ok"
		switch {
		case lost > 0:
			exit, code = "unrecoverable", 1
		case recovered > 0:
			exit = "recovered"
		}
		fmt.Fprintf(&log, "summary:error:%d\nsummary:error_recovered:%d\nsummary:error_unrecoverable:%d\nsummary:exit:%s\n", recovered+lost, recovered, lost, exit)
	}
	return system.Output{ExitCode: code, Stdout: []byte("Loading state from content files...\n"), Stderr: []byte(log.String())}, nil
}
