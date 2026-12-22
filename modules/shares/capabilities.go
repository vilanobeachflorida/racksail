package shares

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

type monitoring struct{ m *Module }

// unitsOf are the services that serve a share.
func unitsOf(s ShareSpec) []string {
	var out []string
	if s.Protocols.SMB {
		out = append(out, smbdUnit)
	}
	if s.Protocols.NFS {
		out = append(out, nfsUnit)
	}
	if s.Protocols.WebDAV {
		out = append(out, webdavUnits[0])
	}
	return out
}

// announcersOf are the services that announce the server while shares
// are reached over SMB, as the settings want them.
func announcersOf(set settings) []string {
	var out []string
	if set.announceMacs() {
		out = append(out, avahiUnit)
	}
	if set.announceWindows() {
		out = append(out, wsddUnit)
	}
	return out
}

// Targets implements capabilities.MonitoringTargets: every share, with the
// services that serve it, and the services that announce the server while
// a share is reached over SMB.
func (t *monitoring) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	var out []capabilities.MonitoringTarget
	overSMB := false
	err := each(ctx, rd, Share, func(s *store.Object[ShareSpec, ShareStatus]) error {
		target := capabilities.MonitoringTarget{Name: s.Spec.Name, Resource: s.ID, Kind: Share.Name(), Scope: s.Scope, Units: unitsOf(s.Spec)}
		for _, u := range target.Units {
			target.Checks = append(target.Checks, reconcile.HealthCheck{Name: strings.TrimSuffix(u, ".service"), Type: reconcile.CheckUnit, Target: u})
		}
		if s.Status.Volume != "" {
			target.DependsOn = []store.ID{s.Status.Volume}
		}
		overSMB = overSMB || s.Spec.Protocols.SMB
		out = append(out, target)
		return nil
	})
	if err != nil || !overSMB {
		return out, err
	}
	set, err := moduleSettings(ctx, rd)
	if err != nil {
		return nil, err
	}
	if units := announcersOf(set); len(units) > 0 {
		target := capabilities.MonitoringTarget{Name: "Announcing the shares", Scope: store.ServerScope(), Units: units}
		for _, u := range units {
			target.Checks = append(target.Checks, reconcile.HealthCheck{Name: strings.TrimSuffix(u, ".service"), Type: reconcile.CheckUnit, Target: u})
		}
		out = append(out, target)
	}
	return out, nil
}

// Collect implements capabilities.MonitoringTargets: what each share takes
// against its quota, its snapshots and recycle bin, and whether the
// services shares use run.
func (t *monitoring) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	svc := t.m.services()
	if svc == nil || svc.Store == nil {
		return nil, nil
	}
	var out []capabilities.MetricSample
	used := map[string]bool{}
	err := each(ctx, svc.Store, Share, func(s *store.Object[ShareSpec, ShareStatus]) error {
		labels := map[string]string{"share": s.Spec.Name}
		out = append(out,
			capabilities.MetricSample{Name: "racksail_shares_share_used_bytes", Help: "What the share's data takes.", Labels: labels, Value: float64(s.Status.UsedBytes), Resource: s.ID},
			capabilities.MetricSample{Name: "racksail_shares_share_snapshots", Help: "How many snapshots the share keeps.", Labels: labels, Value: float64(len(s.Status.Snapshots)), Resource: s.ID},
			capabilities.MetricSample{Name: "racksail_shares_share_recycle_bytes", Help: "What the share's recycle bin holds.", Labels: labels, Value: float64(s.Status.RecycleBytes), Resource: s.ID},
		)
		if s.Spec.QuotaBytes > 0 {
			out = append(out, capabilities.MetricSample{Name: "racksail_shares_share_quota_bytes", Help: "The share's quota.", Labels: labels, Value: float64(s.Spec.QuotaBytes), Resource: s.ID})
		}
		for _, u := range unitsOf(s.Spec) {
			used[u] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if used[smbdUnit] {
		set, err := moduleSettings(ctx, svc.Store)
		if err != nil {
			return nil, err
		}
		for _, u := range announcersOf(set) {
			used[u] = true
		}
	}
	users, locked := 0, 0
	now := time.Now()
	if err := each(ctx, svc.Store, User, func(u *store.Object[UserSpec, UserStatus]) error {
		users++
		if now.Before(u.Status.LockedUntil) {
			locked++
		}
		return nil
	}); err != nil {
		return nil, err
	}
	out = append(out,
		capabilities.MetricSample{Name: "racksail_shares_users", Help: "How many share users there are.", Value: float64(users)},
		capabilities.MetricSample{Name: "racksail_shares_users_locked_out", Help: "How many share users too many wrong passwords keep out of WebDAV now.", Value: float64(locked)},
	)
	if svc.Agent == nil {
		return out, nil
	}
	for _, unit := range slices.Sorted(maps.Keys(used)) {
		st, err := agent.UnitStatus.Call(ctx, svc.Agent, agent.UnitStatusInput{Name: unit}, agent.CallOptions{})
		up := 0.0
		if err == nil && st.Active() {
			up = 1
		}
		out = append(out, capabilities.MetricSample{Name: "racksail_shares_service_up", Help: "Whether a service that serves shares runs.",
			Labels: map[string]string{"service": strings.TrimSuffix(unit, path.Ext(unit))}, Value: up})
	}
	return out, nil
}

type archive struct{ m *Module }

// Kinds implements capabilities.AccountArchive.
func (a *archive) Kinds() []string { return []string{User.Name(), Group.Name(), Share.Name()} }

// Types implements capabilities.AccountArchive.
func (a *archive) Types() []capabilities.ItemType {
	return []capabilities.ItemType{capabilities.ItemShareUser, capabilities.ItemShareGroup, capabilities.ItemShare}
}

func userKey(name string) string  { return "share_user:" + name }
func groupKey(name string) string { return "share_group:" + name }
func shareKey(name string) string { return "share:" + strings.ToLower(name) }

// protocolNames are a share's protocols as archives name them.
func protocolNames(p Protocols) []string {
	var out []string
	if p.SMB {
		out = append(out, "smb")
	}
	if p.NFS {
		out = append(out, "nfs")
	}
	if p.WebDAV {
		out = append(out, "webdav")
	}
	return out
}

// Export implements capabilities.AccountArchive: a share user is an item
// with their password; a share group an item with its members; a share an
// item with the users and groups who may reach it, and its files.
func (a *archive) Export(ctx context.Context, rd store.Reader, r *store.Resource, dir string) (capabilities.ArchiveExport, error) {
	switch r.Kind {
	case User.Name():
		u, err := User.Decode(r)
		if err != nil {
			return capabilities.ArchiveExport{}, err
		}
		key := userKey(u.Spec.Name)
		title := u.Spec.Name
		if u.Spec.FullName != "" {
			title = u.Spec.FullName
		}
		export := capabilities.ArchiveExport{Items: []capabilities.ArchiveItem{{
			Type: capabilities.ItemShareUser, Key: key, Title: title, Resource: u.ID,
			ShareUser: &capabilities.ShareUserItem{Username: u.Spec.Name},
		}}}
		if svc := a.m.services(); svc != nil && svc.Secrets != nil && u.Spec.Password != "" {
			if pw, err := svc.Secrets.Get(ctx, secrets.Ref(u.Spec.Password)); err == nil {
				export.Secrets = append(export.Secrets, capabilities.ArchiveSecret{Item: key, Name: "spec.password", Value: string(pw)})
			}
		}
		return export, nil
	case Group.Name():
		g, err := Group.Decode(r)
		if err != nil {
			return capabilities.ArchiveExport{}, err
		}
		item := &capabilities.ShareGroupItem{Name: g.Spec.Name}
		if err := each(ctx, rd, User, func(u *store.Object[UserSpec, UserStatus]) error {
			if u.Scope == g.Scope && slices.Contains(u.Spec.Groups, g.ID) {
				item.Members = append(item.Members, userKey(u.Spec.Name))
			}
			return nil
		}); err != nil {
			return capabilities.ArchiveExport{}, err
		}
		slices.Sort(item.Members)
		return capabilities.ArchiveExport{Items: []capabilities.ArchiveItem{{
			Type: capabilities.ItemShareGroup, Key: groupKey(g.Spec.Name), Title: g.Spec.Name, Resource: g.ID, ShareGroup: item,
		}}}, nil
	case Share.Name():
		s, err := Share.Decode(r)
		if err != nil {
			return capabilities.ArchiveExport{}, err
		}
		key := shareKey(s.Spec.Name)
		item := &capabilities.ShareItem{
			Name: s.Spec.Name, Protocols: protocolNames(s.Spec.Protocols), ReadOnly: s.Spec.ReadOnly,
			Guest: s.Spec.guest() != GuestOff, TimeMachine: s.Spec.TimeMachine.Enabled, OpenFiles: s.Spec.OpenFiles,
		}
		for _, g := range s.Spec.Access {
			switch {
			case g.User != "":
				u, err := User.Get(ctx, rd, g.User)
				if err != nil {
					continue
				}
				if item.Users == nil {
					item.Users = map[string]string{}
				}
				item.Users[userKey(u.Spec.Name)] = g.Access
			case g.Group != "":
				grp, err := Group.Get(ctx, rd, g.Group)
				if err != nil {
					continue
				}
				if item.Groups == nil {
					item.Groups = map[string]string{}
				}
				item.Groups[groupKey(grp.Spec.Name)] = g.Access
			}
		}
		export := capabilities.ArchiveExport{Items: []capabilities.ArchiveItem{{
			Type: capabilities.ItemShare, Key: key, Title: s.Spec.Name, Resource: s.ID, Share: item,
			Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar, SizeBytes: s.Status.UsedBytes}},
		}}}
		if s.Status.Path == "" {
			return export, nil
		}
		file := "data/shares/" + string(s.ID) + ".tar.gz"
		export.Contents = []capabilities.ArchiveContent{{Type: capabilities.ContentFiles, Resource: s.ID, Item: key, Name: "files", Path: file, Format: capabilities.FormatTar}}
		export.Steps = []agent.Step{PackShare.Titled("Pack the files of "+s.Spec.Name, PackShareInput{Path: s.Status.Path, Dest: path.Join(dir, file)})}
		return export, nil
	}
	return capabilities.ArchiveExport{}, fmt.Errorf("the shares module doesn't archive %s", r.Kind)
}

var importNameCleaner = lazyregexp.New(`[^a-z0-9._-]+`)

// userNameFor makes a share user's name of a name from elsewhere, which
// may have capitals or be longer than names are here.
func userNameFor(name string) string {
	n := importNameCleaner.ReplaceAllString(strings.ToLower(name), "")
	n = strings.TrimLeft(n, "0123456789._-")
	if len(n) > 17 {
		n = n[:17]
	}
	return n
}

// shareNameFor makes a share's name of a name from elsewhere, which may
// hold spaces.
func shareNameFor(name string) string {
	n := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		case r == ' ' || r == '+':
			return '-'
		}
		return -1
	}, name)
	n = strings.TrimLeft(n, "._-")
	if len(n) > 64 {
		n = n[:64]
	}
	return n
}

// freeName returns base, or base with a number after it, that taken
// doesn't have, within max characters.
func freeName(base string, max int, taken func(string) bool) string {
	if !taken(base) {
		return base
	}
	for i := 2; ; i++ {
		suffix := fmt.Sprintf("%d", i)
		b := base
		if len(b)+len(suffix) > max {
			b = b[:max-len(suffix)]
		}
		if !taken(b + suffix) {
			return b + suffix
		}
	}
}

// randomPassword is a password for a share user an import brings without
// one, who stays turned off until someone sets theirs.
func randomPassword() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Import implements capabilities.AccountArchive: share users come back
// with their passwords, or turned off with new ones until someone sets
// theirs, in the groups that come back with them; shares come back with
// the users and groups who may reach them, in the default pool, and their
// files are put in place once their volumes are made.
func (a *archive) Import(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport) (capabilities.ArchivePlan, error) {
	if err := req.Validate(); err != nil {
		return capabilities.ArchivePlan{}, err
	}
	plan := capabilities.ArchivePlan{IDs: map[string]store.ID{}}
	takenUsers, takenGroups, takenShares := map[string]bool{}, map[string]bool{}, map[string]bool{}
	if err := each(ctx, rd, User, func(o *store.Object[UserSpec, UserStatus]) error {
		takenUsers[o.Spec.Name] = true
		return nil
	}); err != nil {
		return plan, err
	}
	if err := each(ctx, rd, Group, func(o *store.Object[GroupSpec, GroupStatus]) error {
		takenGroups[o.Spec.Name] = true
		return nil
	}); err != nil {
		return plan, err
	}
	if err := each(ctx, rd, Share, func(o *store.Object[ShareSpec, ShareStatus]) error {
		takenShares[strings.ToLower(o.Spec.Name)] = true
		return nil
	}); err != nil {
		return plan, err
	}
	// Groups are made first, so their members are made in them.
	memberOf := map[string][]store.ID{}
	for _, it := range req.Items {
		if it.Type != capabilities.ItemShareGroup {
			continue
		}
		base := userNameFor(it.ShareGroup.Name)
		if !groupNamePattern.MatchString(base) {
			plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: it.ShareGroup.Name + " can't be a share group's name here"})
			continue
		}
		name := freeName(base, 17, func(n string) bool { return takenGroups[n] })
		takenGroups[name] = true
		spec := GroupSpec{Name: name}
		// An archive Racksail made says who the group is for.
		if r, ok := req.Resources[it.Resource]; ok && r.Kind == Group.Name() {
			var old GroupSpec
			if json.Unmarshal(r.Spec, &old) == nil && len(checkGroup(GroupSpec{Name: name, Description: old.Description})) == 0 && len(old.Description) <= 200 {
				spec.Description = old.Description
			}
		}
		id := store.NewID(Group.Info().Prefix)
		raw, err := json.Marshal(spec)
		if err != nil {
			return plan, err
		}
		plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpCreate, Kind: Group.Name(), ID: id, Scope: req.Scope, Spec: raw})
		plan.IDs[it.Key] = id
		for _, m := range it.ShareGroup.Members {
			memberOf[m] = append(memberOf[m], id)
		}
	}
	var storage capabilities.StorageAllocation
	for _, it := range req.Items {
		switch it.Type {
		case capabilities.ItemShareUser:
			base := userNameFor(it.ShareUser.Username)
			if !userNamePattern.MatchString(base) || slices.Contains(reservedUserNames, base) {
				plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: it.ShareUser.Username + " can't be a share user's name here"})
				continue
			}
			name := freeName(base, 17, func(n string) bool { return takenUsers[n] || slices.Contains(reservedUserNames, n) })
			takenUsers[name] = true
			spec := UserSpec{Name: name, Groups: memberOf[it.Key]}
			if it.Title != "" && it.Title != it.ShareUser.Username && !strings.ContainsAny(it.Title, "\r\n:") && len(it.Title) <= 100 {
				spec.FullName = it.Title
			}
			pw, ok := req.Secret(it.Key, "spec.password")
			if !ok || checkPassword(pw) != nil {
				// Without its password the user waits, turned off, for
				// someone to set one.
				generated, err := randomPassword()
				if err != nil {
					return plan, err
				}
				pw, spec.Disabled = generated, true
			}
			id := store.NewID(User.Info().Prefix)
			raw, err := json.Marshal(spec)
			if err != nil {
				return plan, err
			}
			plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpCreate, Kind: User.Name(), ID: id, Scope: req.Scope, Spec: raw,
				Secrets: map[string]string{"password": pw}})
			plan.IDs[it.Key] = id
		case capabilities.ItemShare:
			si := it.Share
			name := shareNameFor(si.Name)
			if !shareNamePattern.MatchString(name) || slices.Contains(reservedShareNames, strings.ToLower(name)) {
				plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: si.Name + " can't be a share's name here"})
				continue
			}
			name = freeName(name, 64, func(n string) bool { return takenShares[strings.ToLower(n)] })
			takenShares[strings.ToLower(name)] = true
			// Only the server's own shares are open to its apps.
			spec := ShareSpec{Name: name, ReadOnly: si.ReadOnly, Guest: GuestOff, OpenFiles: si.OpenFiles && req.Scope.Level == store.ScopeServer}
			for _, p := range si.Protocols {
				switch p {
				case "smb":
					spec.Protocols.SMB = true
				case "webdav":
					spec.Protocols.WebDAV = true
				}
			}
			// NFS names the machines it trusts, which are another network's,
			// so an imported share is reached over SMB until someone names
			// this network's.
			if !spec.Protocols.SMB && !spec.Protocols.WebDAV {
				spec.Protocols.SMB = true
			}
			if si.Guest {
				spec.Guest = GuestRead
			}
			id := store.NewID(Share.Info().Prefix)
			data, hasData := req.DataOf(it.Key, "files")
			var vol capabilities.VolumePlan
			// frozen is a share taken in place on a pool still read-only.
			frozen := false
			if hasData {
				if storage == nil {
					s, err := a.m.storage()
					if err != nil {
						return plan, err
					}
					if s == nil {
						return plan, capabilities.ErrNotProvided.New("capability", capabilities.Storage.Info().Title)
					}
					storage = s
				}
				vreq := volumeRequest(capabilities.Owner{ID: id, Kind: Share.Name(), Scope: req.Scope}, spec)
				if data.InPlace {
					pool, dir, ok, err := poolHolding(ctx, rd, storage, data.Path)
					if err != nil {
						return plan, err
					}
					if !ok {
						plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: si.Name + "'s files aren't on one of this server's pools"})
						continue
					}
					// The directory becomes the share's volume as it is, in
					// its pool, and while the pool stays read-only, as an
					// adopted one does until someone makes it writable, so
					// does the share.
					spec.Pool, vreq.Pool, vreq.Existing = pool.ID, pool.ID, dir
					frozen = pool.ReadOnly
					spec.ReadOnly = spec.ReadOnly || frozen
				}
				var err error
				if vol, err = storage.Allocate(ctx, rd, vreq); err != nil {
					return plan, err
				}
				if frozen {
					// On a read-only pool the volume comes before the share,
					// which only a volume there already lets in.
					plan.Changes = append(plan.Changes, vol.Changes...)
				}
			}
			spec.TimeMachine.Enabled = si.TimeMachine && !spec.ReadOnly && spec.Guest == GuestOff
			grant := func(who map[string]string, to func(store.ID, string) Grant) {
				for _, key := range slices.Sorted(maps.Keys(who)) {
					id, ok := plan.IDs[key]
					if !ok {
						id, ok = req.IDs[key]
					}
					if !ok {
						continue
					}
					access := AccessRead
					if who[key] == AccessWrite {
						access = AccessWrite
					}
					spec.Access = append(spec.Access, to(id, access))
				}
			}
			grant(si.Users, func(id store.ID, access string) Grant { return Grant{User: id, Access: access} })
			grant(si.Groups, func(id store.ID, access string) Grant { return Grant{Group: id, Access: access} })
			raw, err := json.Marshal(spec)
			if err != nil {
				return plan, err
			}
			plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpCreate, Kind: Share.Name(), ID: id, Scope: req.Scope, Spec: raw})
			if hasData && data.InPlace && !frozen {
				// Elsewhere it comes after the share, whose own reconcile
				// makes the group the volume's directory is given to first;
				// the share's change finds it planned either way, rather
				// than asking for a new one.
				plan.Changes = append(plan.Changes, vol.Changes...)
			}
			plan.IDs[it.Key] = id
			switch {
			case !hasData:
			case frozen:
				// Files on a read-only pool can't be given to the shares'
				// group; people with access read them as they are.
			case data.InPlace && spec.OpenFiles:
				// Everything on the server may use them as they are.
			case data.InPlace:
				// The data stays where it is; the share reaches it there once
				// its files belong to the shares' group.
				plan.Steps = append(plan.Steps, AdoptShareFiles.Titled("Give "+name+"'s files to the shares' group", SharePathInput{Path: vol.Volume.Path}))
			default:
				// The share's own change asks the storage module for the
				// volume; asking here only said where it will be.
				plan.Steps = append(plan.Steps, ImportShareFiles.Titled("Put the files of "+name+" in place", ImportShareInput{
					Path: vol.Volume.Path, From: data.Path, Unpacked: data.Unpacked, Open: spec.OpenFiles,
				}))
			}
		}
	}
	return plan, nil
}

// poolHolding finds the pool a directory is in, and where the pool has it:
// a migration finds the files of a pool of one disk on the disk itself,
// and the share uses them where files of disks the pool gets later join
// them.
func poolHolding(ctx context.Context, rd store.Reader, storage capabilities.StorageAllocation, dir string) (capabilities.StoragePool, string, bool, error) {
	pools, err := storage.Pools(ctx, rd)
	if err != nil {
		return capabilities.StoragePool{}, "", false, err
	}
	var found capabilities.StoragePool
	var at string
	for _, p := range pools {
		// The deepest mount wins, for a pool mounted inside another's
		// directory.
		if in, ok := p.Holds(dir); ok && len(p.Mount) > len(found.Mount) {
			found, at = p, in
		}
	}
	return found, at, found.ID != "", nil
}

// hasVolume reports whether a share has its volume already, as one a
// migration takes in place does from the change that makes it.
func hasVolume(ctx context.Context, rd store.Reader, storage capabilities.StorageAllocation, id store.ID) (bool, error) {
	vols, err := storage.Volumes(ctx, rd, id)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(vols, func(v capabilities.StorageVolume) bool { return v.Name == volumeName }), nil
}

// archiveRoots are where archives are made and unpacked: the panel's state
// and the accounts' area, where backups and migrations stage them.
var archiveRoots = []string{system.StateDir + "/", "/srv/racksail/"}

func inArchiveRoots(p string) bool {
	return path.Clean(p) == p && slices.ContainsFunc(archiveRoots, func(r string) bool { return strings.HasPrefix(p, r) })
}

// archiveRootOf is the archive root a path is in.
func archiveRootOf(p string) string {
	for _, r := range archiveRoots {
		if strings.HasPrefix(p, r) {
			return strings.TrimSuffix(r, "/")
		}
	}
	return path.Dir(p)
}

// mkdirsBelow makes a directory and those above it up to root, which is
// there already.
func mkdirsBelow(ctx context.Context, files system.Files, root, dir string) error {
	if dir == root || !strings.HasPrefix(dir, root+"/") {
		return nil
	}
	if _, err := files.Stat(ctx, dir); err == nil {
		return nil
	}
	if err := mkdirsBelow(ctx, files, root, path.Dir(dir)); err != nil {
		return err
	}
	return ensureDir(ctx, files, dir)
}

// PackShareInput packs a share's files into an archive's directory.
type PackShareInput struct {
	Path string `json:"path" doc:"The share's directory on the data disks"`
	Dest string `json:"dest" doc:"The archive file to write, a .tar.gz in an archive's directory"`
}

// Validate implements agent.Input.
func (in PackShareInput) Validate() error {
	if err := checkSharePath(in.Path); err != nil {
		return err
	}
	if !inArchiveRoots(in.Dest) || !strings.HasSuffix(in.Dest, ".tar.gz") {
		return fmt.Errorf("archive %q must be a .tar.gz in an archive's directory: %w", in.Dest, system.ErrInvalid)
	}
	return nil
}

// PackShare packs a share's files, without following links and leaving out
// its recycle bin, into an archive's directory.
var PackShare = agent.Register(agent.Def[PackShareInput, agent.ArchiveResult]{
	Name:        "shares.PackShare",
	Summary:     "Pack a share's files",
	Description: "Packs a share's directory into a tar.gz in an archive's directory, keeping links as links and leaving out the recycle bin.",
	Effects: func(in PackShareInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: in.Dest, Source: in.Path}}
	},
	Run: func(ctx context.Context, env *agent.Env, in PackShareInput) (agent.ArchiveResult, error) {
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: in.Dest, Source: in.Path}
		if env.Check {
			return agent.ArchiveResult{Result: agent.Changed(effect)}, nil
		}
		if err := noLinks(ctx, env, in.Path); err != nil {
			return agent.ArchiveResult{}, err
		}
		// The archive is packed beside the share, out of its quota, and
		// copied where it goes.
		tree, err := env.System.Files.Beneath(system.DataDisksDir).OpenTree(ctx, path.Dir(in.Path))
		if err != nil {
			return agent.ArchiveResult{}, err
		}
		defer tree.Close()
		tmp := system.TreeTempPrefix + "pack-" + path.Base(path.Dir(in.Path)) + ".tar.gz"
		stats, err := system.Pack(ctx, tree, system.PackSpec{
			Source: path.Base(in.Path), Dest: tmp, Format: system.FormatTarGz, Exclude: []string{recycleDir}, Perm: 0o600,
		})
		if err != nil {
			_ = tree.Remove(tmp)
			return agent.ArchiveResult{}, err
		}
		defer tree.Remove(tmp)
		r, err := tree.Open(tmp)
		if err != nil {
			return agent.ArchiveResult{}, err
		}
		defer r.Close()
		root := archiveRootOf(in.Dest)
		dest := env.System.Files.Beneath(root)
		if err := mkdirsBelow(ctx, dest, root, path.Dir(in.Dest)); err != nil {
			return agent.ArchiveResult{}, err
		}
		if err := dest.WriteFrom(ctx, in.Dest, r, 0o600, system.Owner{}); err != nil {
			return agent.ArchiveResult{}, err
		}
		effect.DiskBytes = stats.Bytes
		return agent.ArchiveResult{Result: agent.Changed(effect), Stats: stats}, nil
	},
})

// ImportShareInput puts a share's imported files in place.
type ImportShareInput struct {
	Path string `json:"path" doc:"The share's directory on the data disks"`
	// From is a .tar.gz, or a directory when Unpacked.
	From     string `json:"from" doc:"The archive file, or the directory of files when unpacked"`
	Unpacked bool   `json:"unpacked,omitempty" doc:"Whether From is a directory of the files"`
	Open     bool   `json:"open,omitempty" doc:"Whether everything on the server may read and change the files, as a share whose files are open to its apps has them"`
}

// Validate implements agent.Input.
func (in ImportShareInput) Validate() error {
	if err := checkSharePath(in.Path); err != nil {
		return err
	}
	if !inArchiveRoots(in.From) {
		return fmt.Errorf("%q isn't an archive's or a migration's: %w", in.From, system.ErrInvalid)
	}
	return nil
}

// shareFiles owns what is put into a share, and openFiles what is put into
// an open one (ShareSpec.OpenFiles).
var (
	shareFiles = system.Owner{User: "root", Group: sharesGroup}
	openFiles  = system.Owner{User: "root", Group: openGroup}
)

// ImportShareFiles unpacks a share's files from an archive, or copies them
// from a migration's staging, into the share's directory.
var ImportShareFiles = agent.Register(agent.Def[ImportShareInput, agent.Result]{
	Name:    "shares.ImportShareFiles",
	Summary: "Put a share's imported files in place",
	Description: "Unpacks a share's files from an archive, or copies them from a migration's staging, into the share's directory, " +
		"in the shares' group, or open to everything on the server for a share whose files are, never following a link out of either.",
	Effects: func(in ImportShareInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "unpack", Target: in.Path, Source: in.From}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ImportShareInput) (agent.Result, error) {
		effect := system.Effect{Type: system.EffectFile, Action: "unpack", Target: in.Path, Source: in.From}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if err := noLinks(ctx, env, in.Path); err != nil {
			return agent.Result{}, err
		}
		to := env.System.Files.Beneath(in.Path)
		if in.Unpacked {
			from := env.System.Files.Beneath(path.Dir(in.From))
			entries, err := from.ReadDir(ctx, in.From)
			if err != nil {
				return agent.Result{}, err
			}
			for _, e := range entries {
				name := path.Base(e.Path)
				if err := copyTree(ctx, from, to, path.Join(in.From, name), path.Join(in.Path, name), in.Open); err != nil {
					return agent.Result{}, err
				}
			}
			return agent.Changed(effect), nil
		}
		archive, err := env.System.Files.Beneath(path.Dir(in.From)).Open(ctx, in.From)
		if err != nil {
			return agent.Result{}, err
		}
		defer archive.Close()
		tree, err := env.System.Files.Beneath(system.DataDisksDir).OpenTree(ctx, path.Dir(in.Path))
		if err != nil {
			return agent.Result{}, err
		}
		defer tree.Close()
		tmp := system.TreeTempPrefix + "import-" + path.Base(path.Dir(in.Path)) + ".tar.gz"
		if _, err := tree.Create(tmp, archive, 0o600, system.Owner{}); err != nil {
			return agent.Result{}, err
		}
		defer tree.Remove(tmp)
		owner := shareFiles
		if in.Open {
			owner = openFiles
		}
		// The archive holds what is in the share's directory.
		if _, err := system.Unpack(ctx, tree, system.UnpackSpec{Archive: tmp, Dest: path.Base(in.Path), Format: system.FormatTarGz, Owner: owner, Merge: true}); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// copyTree copies a directory from one view to another, without following
// links, into the shares' group, or open to everything on the server.
func copyTree(ctx context.Context, from, to system.Files, src, dst string, open bool) error {
	info, err := from.Stat(ctx, src)
	if err != nil {
		return err
	}
	owner, dirMode, fileMode := shareFiles, fs.FileMode(0o770), (info.Perm()&0o770)|0o660
	if open {
		owner, dirMode, fileMode = openFiles, 0o777, info.Perm()|0o666
	}
	switch {
	case info.IsSymlink():
		return to.Symlink(ctx, info.Target, dst)
	case info.IsDir():
		if err := to.Mkdir(ctx, dst, dirMode, owner); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
			return err
		}
		entries, err := from.ReadDir(ctx, src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			name := path.Base(e.Path)
			if err := copyTree(ctx, from, to, path.Join(src, name), path.Join(dst, name), open); err != nil {
				return err
			}
		}
		return nil
	case info.Mode.IsRegular():
		r, err := from.Open(ctx, src)
		if err != nil {
			return err
		}
		defer r.Close()
		return to.WriteFrom(ctx, dst, r, fileMode, owner)
	}
	return nil
}
