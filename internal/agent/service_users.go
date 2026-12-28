package agent

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// ServiceUsers are the users and groups Racksail made for its services and its
// shares, by name, with the numbers they have. Files name their owners by
// number, so a server that takes over the disks of another, or gets its files
// from a backup, has to give them the same ones.
type ServiceUsers struct {
	Users  map[string]int `json:"users,omitempty" doc:"The user ID of each user"`
	Groups map[string]int `json:"groups,omitempty" doc:"The group ID of each group"`
}

// serviceID reports whether a name and a number are of a user or group
// Racksail makes for its services. The platform's own are the installer's to
// make.
func serviceID(name string, id int) bool {
	return checkAccountName("user", name) == nil && strings.HasPrefix(name, "racksail-") && !slices.Contains(platformUsers, name) && id >= 100 && id <= 999
}

// ListServiceUsers lists the users and groups of Racksail's services, for a
// backup of the server to keep their numbers.
var ListServiceUsers = Register(Def[Empty, ServiceUsers]{
	Name:    "ListServiceUsers",
	Summary: "List the users and groups of Racksail's services",
	Description: "Returns the racksail-* system users and groups made for services and shares, with their numbers. A backup of the server keeps them, " +
		"since files name their owners by number, so that a server restored from it gives them the same ones.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, _ Empty) (ServiceUsers, error) {
		us, err := env.System.Users.ListUsers(ctx)
		if err != nil {
			return ServiceUsers{}, err
		}
		gs, err := env.System.Users.ListGroups(ctx)
		if err != nil {
			return ServiceUsers{}, err
		}
		out := ServiceUsers{Users: map[string]int{}, Groups: map[string]int{}}
		for _, u := range us {
			if serviceID(u.Name, u.UID) {
				out.Users[u.Name] = u.UID
			}
		}
		for _, g := range gs {
			if serviceID(g.Name, g.GID) {
				out.Groups[g.Name] = g.GID
			}
		}
		return out, nil
	},
})

// MakeServiceUsers makes the users and groups of another server's services on
// this one, with the numbers they had there. It returns those that have
// another number here, since theirs is someone else's or they were here
// already: files of theirs that come from there aren't theirs any more.
func MakeServiceUsers(ctx context.Context, users system.Users, had ServiceUsers) (others []string, err error) {
	us, err := users.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	gs, err := users.ListGroups(ctx)
	if err != nil {
		return nil, err
	}
	hereUsers, takenUIDs := map[string]int{}, map[int]bool{}
	for _, u := range us {
		hereUsers[u.Name], takenUIDs[u.UID] = u.UID, true
	}
	hereGroups, takenGIDs := map[string]int{}, map[int]bool{}
	for _, g := range gs {
		hereGroups[g.Name], takenGIDs[g.GID] = g.GID, true
	}
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(had.Groups)) {
		gid := had.Groups[name]
		if !serviceID(name, gid) {
			continue
		}
		if here, ok := hereGroups[name]; ok || takenGIDs[gid] {
			if !ok || here != gid {
				others = append(others, "the group "+name)
			}
			continue
		}
		if err := users.CreateGroup(ctx, system.Group{Name: name, GID: gid, System: true}); err != nil {
			errs = append(errs, err)
			continue
		}
		hereGroups[name], takenGIDs[gid] = gid, true
	}
	// add makes a user in the group of its name, which would be in the way of
	// one made later.
	add := func(name string, uid int) {
		u := system.User{Name: name, UID: uid, GID: hereGroups[name], Home: "/nonexistent", System: true, Locked: true}
		if err := users.CreateUser(ctx, u); err != nil {
			errs = append(errs, err)
		}
	}
	// Those whose number is taken come last: the system picks another for
	// them, which mustn't be one that is still to be given.
	var last []string
	for _, name := range slices.Sorted(maps.Keys(had.Users)) {
		uid := had.Users[name]
		if !serviceID(name, uid) {
			continue
		}
		here, ok := hereUsers[name]
		switch {
		case ok && here == uid:
		case ok:
			others = append(others, name)
		case takenUIDs[uid]:
			others, last = append(others, name), append(last, name)
		default:
			add(name, uid)
			takenUIDs[uid] = true
		}
	}
	for _, name := range last {
		add(name, 0)
	}
	return others, errors.Join(errs...)
}
