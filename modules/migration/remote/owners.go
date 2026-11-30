package remote

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Copies are written as User, so what a copy brings loses the owners its
// files had on the source, such as Unraid's nobody and users (99 and
// 100), which an app that runs as its own user needs on its data. The
// owners are numbers, which may be this server's users and groups too:
// the copy keeps root where the source has it, the users group, which
// brings no privilege, and the IDs of people's own users and those no one
// has that the system won't give a service, and refuses the rest.
const (
	// firstSystemID to firstRegularID are the IDs Debian gives the users
	// and groups packages make, so one no one has now may be a service's
	// later. Below them are those it gives out itself, the same on every
	// server, which no package is given.
	firstSystemID  = 100
	firstRegularID = 1000
	// firstReservedID starts what neither a copy nor an account takes:
	// the IDs systemd gives services of its own, nobody's, and the
	// subordinate IDs of accounts' rootless containers.
	firstReservedID = 60000
	// usersGroup is the group of the files people share, Unraid's too.
	usersGroup = "users"
	// maxRefusedNamed is how many of the owners refused a copy names.
	maxRefusedNamed = 10
	// maxListedName is the longest entry of the source's listing read.
	maxListedName = 64 << 10
)

// ownerPolicy says which of the owners a source recorded a copy keeps
// here, given this server's users and groups.
type ownerPolicy struct {
	users  map[int]system.User
	groups map[int]system.Group
}

func newOwnerPolicy(ctx context.Context, users system.Users) (ownerPolicy, error) {
	p := ownerPolicy{users: map[int]system.User{}, groups: map[int]system.Group{}}
	us, err := users.ListUsers(ctx)
	if err != nil {
		return p, fmt.Errorf("reading this server's users: %w", err)
	}
	for _, u := range us {
		p.users[u.UID] = u
	}
	gs, err := users.ListGroups(ctx)
	if err != nil {
		return p, fmt.Errorf("reading this server's groups: %w", err)
	}
	for _, g := range gs {
		p.groups[g.GID] = g
	}
	return p, nil
}

// reserved says an ID is one this server keeps for itself whoever has it,
// or may give a service of its own later: those packages are given, the
// accounts', and the ranges from firstReservedID on, nobody's among them.
func reserved(id int) bool {
	switch {
	case id < 0, id >= firstReservedID:
		return true
	case id >= firstSystemID && id < firstRegularID:
		return true
	}
	return id >= system.AccountUIDMin && id <= system.AccountUIDMax
}

// userKept says whether files may be owned here by a user ID the source
// recorded: root's, one below 100 that no user here has, or one from 1000
// on that no system account or user with a name the system keeps has.
func (p ownerPolicy) userKept(uid int) bool {
	u, ok := p.users[uid]
	switch {
	case uid == 0:
		return true
	case reserved(uid):
		return false
	case uid < firstSystemID:
		return !ok
	}
	return !ok || !u.System && !agent.ReservedName(u.Name)
}

// groupKept says the same of a group ID, the users group allowed.
func (p ownerPolicy) groupKept(gid int) bool {
	g, ok := p.groups[gid]
	switch {
	case gid == 0, ok && g.Name == usersGroup:
		return true
	case reserved(gid):
		return false
	case gid < firstSystemID:
		return !ok
	}
	return !ok || !g.System && !agent.ReservedName(g.Name)
}

// KeepOwnersInput gives what a copy wrote the numeric owners its files
// have on the source.
type KeepOwnersInput struct {
	// Dest is what the copy wrote, in the migration's staging directory.
	Dest string `json:"dest" doc:"What the copy wrote, a directory or a file, in a migration's staging directory"`
	// Conn and Source are where a copy over SSH read: find lists the
	// owners there.
	Conn   *Conn  `json:"conn,omitempty" doc:"How the source is reached, for a copy made over SSH"`
	Source string `json:"source,omitempty" doc:"The directory or file on the source the copy is of" example:"/mnt/user/appdata/plex"`
	// Root and Path are where a copy from a directory mounted here read.
	Root string `json:"root,omitempty" doc:"The mounted directory the copy is of, for a copy made from one"`
	Path string `json:"path,omitempty" doc:"The directory or file below it; itself when left out"`
}

// Validate implements agent.Input.
func (in KeepOwnersInput) Validate() error {
	if err := checkStaging(in.Dest); err != nil {
		return err
	}
	switch {
	case in.Conn != nil && in.Root == "" && in.Path == "":
		if err := in.Conn.Validate(); err != nil {
			return err
		}
		if !path.IsAbs(in.Source) || path.Clean(in.Source) != in.Source || strings.ContainsFunc(in.Source, unicode.IsControl) || len(in.Source) > 4096 {
			return fmt.Errorf("%q isn't a clean absolute path on the source", in.Source)
		}
		return nil
	case in.Conn == nil && in.Source == "" && in.Root != "":
		if err := CheckMounted(in.Root); err != nil {
			return err
		}
		return checkRel(in.Path)
	}
	return errors.New("the owners are read over SSH or from a mounted directory, one of them")
}

// OwnersStats is what giving a copy owners did.
type OwnersStats struct {
	Set int64 `json:"set" doc:"Files, directories and links that have the owners asked for"`
	// Refused counts what has an owner or group this server keeps for
	// itself, which is the migration user's.
	Refused int64 `json:"refused,omitempty" doc:"What has an owner or group this server keeps for itself, which is the migration user's"`
	// Skipped counts what the source lists that isn't reached in the copy
	// without following a link, has other names or is neither a file, a
	// directory nor a link; Missing what the copy doesn't have.
	Skipped int64 `json:"skipped,omitempty" doc:"What is reached only through a link, has other names, or is neither a file, a directory nor a link, which is left alone"`
	Missing int64 `json:"missing,omitempty" doc:"What the source has that the copy doesn't, such as what it left out"`
	// RefusedOwners are the first of the owners refused, as uid:gid.
	RefusedOwners []string `json:"refusedOwners,omitempty" doc:"The first of the owners refused, as uid:gid"`
}

// KeepOwners gives copied files the owners they have on the source.
var KeepOwners = agent.Register(agent.Def[KeepOwnersInput, OwnersStats]{
	Name:    "migration.KeepOwners",
	Summary: "Give copied files their owners on the source",
	Description: "Gives what a copy wrote into a migration's staging directory the numeric owners its files, directories and links have on " +
		"the source, as find lists them there over SSH, as the migration's own user, or a mounted directory's tree has them, through a " +
		"tree of the copy that follows no link: a link is given owners itself, and what the source lists through one is left alone, as is " +
		"a file with other names. Owners this server keeps for itself are refused, and what has one is the migration user's: a user or " +
		"group below 100 that this server has, but the users group, those from 100 to 999, which packages' users and groups are given, one " +
		"from 1000 on that is a system account's or has a reserved name, the accounts' IDs, and those from 60000 on, nobody's among them. " +
		"Root is kept where the source has it, and a file given owners loses its set-ID bits.",
	Sensitive: true,
	Effects: func(in KeepOwnersInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "chown", Target: in.Dest, Detail: "the owners on the source"}}
	},
	Run: func(ctx context.Context, env *agent.Env, in KeepOwnersInput) (OwnersStats, error) {
		if env.Check {
			return OwnersStats{}, nil
		}
		policy, err := newOwnerPolicy(ctx, env.System.Users)
		if err != nil {
			return OwnersStats{}, err
		}
		u, err := env.System.Users.LookupUser(ctx, User)
		if err != nil {
			return OwnersStats{}, fmt.Errorf("looking up %s: %w", User, err)
		}
		c, err := openCopy(ctx, env, in.Dest)
		if err != nil {
			return OwnersStats{}, err
		}
		defer c.close()
		c.policy, c.mine = &policy, [2]int{u.UID, u.GID}
		if in.Conn != nil {
			err = c.fromSSH(ctx, env, in)
		} else {
			err = c.fromMounted(ctx, env, in)
		}
		return c.st, err
	},
})

// ReclaimInput gives a copy back to the migration's user.
type ReclaimInput struct {
	Dest string `json:"dest" doc:"What a copy wrote, a directory or a file, in a migration's staging directory"`
}

// Validate implements agent.Input.
func (in ReclaimInput) Validate() error { return checkStaging(in.Dest) }

// ReclaimCopy gives a copy back to the migration's user.
var ReclaimCopy = agent.Register(agent.Def[ReclaimInput, OwnersStats]{
	Name:    "migration.ReclaimCopy",
	Summary: "Give a copy back to the migration's user",
	Description: "Gives everything a copy wrote into a migration's staging directory back to the migration's own user, which rsync writes " +
		"there as when it copies again, after migration.KeepOwners gave it the owners it has on the source, through a tree of the copy " +
		"that follows no link: a link is given back itself. A copy not made yet is nothing to do.",
	Effects: func(in ReclaimInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "chown", Target: in.Dest, Detail: User}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ReclaimInput) (OwnersStats, error) {
		if env.Check {
			return OwnersStats{}, nil
		}
		u, err := env.System.Users.LookupUser(ctx, User)
		if err != nil {
			return OwnersStats{}, fmt.Errorf("looking up %s: %w", User, err)
		}
		c, err := openCopy(ctx, env, in.Dest)
		if errors.Is(err, system.ErrNotFound) {
			return OwnersStats{}, nil
		}
		if err != nil {
			return OwnersStats{}, err
		}
		defer c.close()
		return c.st, c.reclaim(ctx, u.UID, u.GID)
	},
})

// KeepMountedOwners gives what a copy of a mounted directory's path wrote
// at dest the owners its files have there.
func KeepMountedOwners(ctx context.Context, client agent.Client, owner store.ID, root, rel, dest string) (OwnersStats, error) {
	return KeepOwners.Call(ctx, client, KeepOwnersInput{Root: root, Path: rel, Dest: dest}, agent.CallOptions{Owner: owner})
}

// Reclaim gives what a copy wrote at dest back to the migration's user.
func Reclaim(ctx context.Context, client agent.Client, owner store.ID, dest string) (OwnersStats, error) {
	return ReclaimCopy.Call(ctx, client, ReclaimInput{Dest: dest}, agent.CallOptions{Owner: owner})
}

// ownedCopy is what a copy wrote, opened as a tree that follows no link:
// a directory, or the directory holding a file, which is then alone
// given owners.
type ownedCopy struct {
	tree   system.Tree
	owners system.TreeOwners
	// file is the name of the file a copy of one is, in its directory.
	file   string
	policy *ownerPolicy
	// mine is the migration user's IDs, which what has an owner this
	// server keeps for itself is given.
	mine [2]int
	st   OwnersStats
}

func openCopy(ctx context.Context, env *agent.Env, dest string) (*ownedCopy, error) {
	files := env.System.Files.Beneath(StagingRoot)
	info, err := files.Stat(ctx, dest)
	if err != nil {
		return nil, err
	}
	c := &ownedCopy{}
	switch {
	case info.IsDir() && !info.IsSymlink():
		c.tree, err = files.OpenTree(ctx, dest)
	case info.Mode.IsRegular():
		c.tree, err = files.OpenTree(ctx, path.Dir(dest))
		c.file = path.Base(dest)
	default:
		return nil, fmt.Errorf("%s isn't a file or a directory: %w", dest, system.ErrInvalid)
	}
	if err != nil {
		return nil, err
	}
	owners, ok := c.tree.(system.TreeOwners)
	if !ok {
		c.tree.Close()
		return nil, fmt.Errorf("this server's files can't be given owners: %w", errors.ErrUnsupported)
	}
	c.owners = owners
	return c, nil
}

func (c *ownedCopy) close() { c.tree.Close() }

// name is the name in the tree of what is at rel below what was copied,
// and false for what a copy of a file doesn't have.
func (c *ownedCopy) name(rel string) (string, bool) {
	switch {
	case c.file != "" && rel == "":
		return c.file, true
	case c.file != "":
		return "", false
	case rel == "":
		return ".", true
	}
	return rel, true
}

// set gives what is at rel below what was copied the owners it has on the
// source, unless this server keeps one of them for itself.
func (c *ownedCopy) set(rel string, uid, gid int) error {
	name, ok := c.name(rel)
	if !ok {
		c.st.Missing++
		return nil
	}
	if c.policy.userKept(uid) && c.policy.groupKept(gid) {
		return c.own(name, uid, gid)
	}
	// Given the migration user, as a copy again leaves an unchanged file
	// with the owners an earlier one kept.
	given, err := c.give(name, c.mine[0], c.mine[1])
	if !given {
		return err
	}
	c.st.Refused++
	if owner := strconv.Itoa(uid) + ":" + strconv.Itoa(gid); len(c.st.RefusedOwners) < maxRefusedNamed && !slices.Contains(c.st.RefusedOwners, owner) {
		c.st.RefusedOwners = append(c.st.RefusedOwners, owner)
	}
	return nil
}

// own gives one name of the tree owners, counting what it couldn't.
func (c *ownedCopy) own(name string, uid, gid int) error {
	given, err := c.give(name, uid, gid)
	if given {
		c.st.Set++
	}
	return err
}

// give gives one name of the tree owners and says whether it did,
// counting what the copy doesn't have and what it leaves alone.
func (c *ownedCopy) give(name string, uid, gid int) (bool, error) {
	err := c.owners.SetOwnerIDs(name, uid, gid)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, system.ErrNotFound):
		c.st.Missing++
	case errors.Is(err, system.ErrInvalid):
		c.st.Skipped++
	default:
		return false, err
	}
	return false, nil
}

// fromSSH gives the copy the owners find lists on the source, read as it
// prints them, so a large tree never passes through memory.
func (c *ownedCopy) fromSSH(ctx context.Context, env *agent.Env, in KeepOwnersInput) error {
	if err := checkOwn(ctx, env, in.Conn.Addr); err != nil {
		return err
	}
	cl, err := openCall(ctx, env, in.Conn, nil)
	if err != nil {
		return err
	}
	defer cl.close(ctx)
	pr, pw := io.Pipe()
	listed := make(chan error, 1)
	var entries int64
	go func() {
		n, err := c.readListing(pr)
		entries = n
		// A listing that can't be applied stops find.
		pr.CloseWithError(err)
		listed <- err
	}()
	// rsync copies a directory's contents from its path with a slash after
	// it, through a link to the directory, and find lists the same then.
	from := in.Source
	if c.file == "" {
		from = strings.TrimSuffix(from, "/") + "/"
	}
	argv := []string{programFind, from, "-printf", `%U %G %P\0`}
	prog, args := sshArgs(cl.dir, in.Conn.Port, in.Conn.Password != "", in.Conn.User, in.Conn.Addr, argv)
	out, err := env.System.Exec.Run(ctx, system.Command{
		Path: prog, Args: args, User: User, Env: []string{"HOME=" + cl.dir}, Stdout: pw, Timeout: copyTimeout,
	})
	code, err := exitOf(out, err)
	pw.Close()
	lerr := <-listed
	switch {
	// A listing that couldn't be applied stopped find, which then failed
	// writing to it.
	case lerr != nil:
		return lerr
	case err != nil:
		return err
	case code == unreachable:
		return reachError(out.Stderr)
	// find says 1 when something below went or couldn't be read, as on a
	// live server: the rest is listed.
	case code == 1 && entries > 0:
		return nil
	case code != 0:
		return fmt.Errorf("listing the owners of %s failed (%d): %s", in.Source, code, trimStderr(out.Stderr))
	}
	return nil
}

// readListing applies what find printed: the user and group IDs and the
// path below what was copied of each entry, which ends with a NUL.
func (c *ownedCopy) readListing(r io.Reader) (int64, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxListedName)
	sc.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, 0); i >= 0 {
			return i + 1, data[:i], nil
		}
		if atEOF && len(data) > 0 {
			return len(data), data, nil
		}
		return 0, nil, nil
	})
	var n int64
	for sc.Scan() {
		uid, rest, ok1 := strings.Cut(sc.Text(), " ")
		gid, rel, ok2 := strings.Cut(rest, " ")
		u, err1 := strconv.Atoi(uid)
		g, err2 := strconv.Atoi(gid)
		if !ok1 || !ok2 || err1 != nil || err2 != nil {
			continue
		}
		n++
		if err := c.set(rel, u, g); err != nil {
			return n, err
		}
	}
	return n, sc.Err()
}

// fromMounted gives the copy the owners a mounted directory's tree has,
// walking it without following a link.
func (c *ownedCopy) fromMounted(ctx context.Context, env *agent.Env, in KeepOwnersInput) error {
	src, err := openMounted(ctx, env, in.Root)
	if err != nil {
		return err
	}
	defer src.Close()
	from := in.Path
	if from == "" {
		from = "."
	}
	info, err := src.Lstat(from)
	if err != nil {
		return err
	}
	if err := c.set("", info.UID, info.GID); err != nil || !info.IsDir() || info.IsSymlink() {
		return err
	}
	dirs := []string{""}
	for len(dirs) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		rel := dirs[len(dirs)-1]
		dirs = dirs[:len(dirs)-1]
		list, err := src.ReadDir(path.Join(from, rel))
		if err != nil {
			return err
		}
		for _, f := range list {
			r := path.Join(rel, path.Base(f.Path))
			if err := c.set(r, f.UID, f.GID); err != nil {
				return err
			}
			if f.IsDir() && !f.IsSymlink() {
				dirs = append(dirs, r)
			}
		}
	}
	return nil
}

// reclaim gives everything in the copy the user and group, walking it
// without following a link.
func (c *ownedCopy) reclaim(ctx context.Context, uid, gid int) error {
	if c.file != "" {
		return c.own(c.file, uid, gid)
	}
	if err := c.own(".", uid, gid); err != nil {
		return err
	}
	dirs := []string{"."}
	for len(dirs) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		dir := dirs[len(dirs)-1]
		dirs = dirs[:len(dirs)-1]
		list, err := c.tree.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, f := range list {
			name := path.Join(dir, path.Base(f.Path))
			if err := c.own(name, uid, gid); err != nil {
				return err
			}
			if f.IsDir() && !f.IsSymlink() {
				dirs = append(dirs, name)
			}
		}
	}
	return nil
}
