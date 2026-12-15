package usb

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Accounts are the files that name a server's users and groups.
type Accounts struct {
	Passwd, Shadow, Group, Gshadow, Subuid, Subgid []byte
}

// accountFile is one of the files of Accounts.
type accountFile struct {
	Path  string
	Mode  uint32
	Group string
	of    func(*Accounts) *[]byte
}

var accountFiles = []accountFile{
	{"/etc/passwd", 0o644, "root", func(a *Accounts) *[]byte { return &a.Passwd }},
	{"/etc/group", 0o644, "root", func(a *Accounts) *[]byte { return &a.Group }},
	{"/etc/shadow", 0o640, "shadow", func(a *Accounts) *[]byte { return &a.Shadow }},
	{"/etc/gshadow", 0o640, "shadow", func(a *Accounts) *[]byte { return &a.Gshadow }},
	{"/etc/subuid", 0o644, "root", func(a *Accounts) *[]byte { return &a.Subuid }},
	{"/etc/subgid", 0o644, "root", func(a *Accounts) *[]byte { return &a.Subgid }},
}

// The numbers Debian gives the users and groups of services.
const (
	systemIDMin = 100
	systemIDMax = 999
)

// Moved says which of the image's numbers the server uses for someone
// else, or under another number: the image's number, and the name whose
// files they are.
type Moved struct {
	Users  map[int]string
	Groups map[int]string
}

// Empty reports whether every number of the image is the server's too.
func (m Moved) Empty() bool { return len(m.Users) == 0 && len(m.Groups) == 0 }

// fields of the files.
const (
	passwdUID, passwdGID, passwdFields = 2, 3, 7
	groupGID, groupMembers             = 2, 3
	groupFields                        = 4
	shadowFields                       = 9
)

// records splits a file into its entries, leaving out lines that aren't
// entries.
func records(data []byte, fields int) [][]string {
	var out [][]string
	for line := range bytes.Lines(data) {
		f := strings.Split(strings.TrimSuffix(string(line), "\n"), ":")
		if len(f) == fields && f[0] != "" {
			out = append(out, f)
		}
	}
	return out
}

func joinRecords(recs [][]string) []byte {
	var b bytes.Buffer
	for _, r := range recs {
		b.WriteString(strings.Join(r, ":"))
		b.WriteByte('\n')
	}
	return b.Bytes()
}

func find(recs [][]string, name string) []string {
	if i := slices.IndexFunc(recs, func(r []string) bool { return r[0] == name }); i >= 0 {
		return recs[i]
	}
	return nil
}

// numbers are the IDs a file's entries have.
func numbers(recs [][]string, field int) (map[int]bool, error) {
	used := map[int]bool{}
	for _, r := range recs {
		n, err := strconv.Atoi(r[field])
		if err != nil || n < 0 {
			return nil, fmt.Errorf("%s has the number %q: %w", r[0], r[field], system.ErrInvalid)
		}
		used[n] = true
	}
	return used, nil
}

// freeID picks a number for a service's user or group that nobody has.
func freeID(used ...map[int]bool) (int, error) {
	for n := systemIDMax; n >= systemIDMin; n-- {
		if !slices.ContainsFunc(used, func(u map[int]bool) bool { return u[n] }) {
			return n, nil
		}
	}
	return 0, fmt.Errorf("no number is left for another service's user: %w", system.ErrInvalid)
}

func union(a, b string) string {
	var out []string
	for name := range strings.SplitSeq(a+","+b, ",") {
		if name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return strings.Join(out, ",")
}

// MergeAccounts puts the users and groups a server has together with those
// its image brings. Who the server knows keeps the number, the password and
// the groups they have there, since files on its pools carry the numbers; a
// newer image's new users join them under their own number, or under a free
// one when the server has given theirs to someone else. What the image's
// files must be given to then is in Moved.
//
// The server's files may be only a part, such as the administrator's
// entries a stick keeps: the rest comes from the image.
func MergeAccounts(server, image Accounts) (Accounts, Moved, error) {
	moved := Moved{Users: map[int]string{}, Groups: map[int]string{}}
	groups, imageGroups := records(server.Group, groupFields), records(image.Group, groupFields)
	usedGroups, err := numbers(groups, groupGID)
	if err != nil {
		return Accounts{}, Moved{}, err
	}
	fromImage, err := numbers(imageGroups, groupGID)
	if err != nil {
		return Accounts{}, Moved{}, err
	}
	for _, g := range imageGroups {
		id, _ := strconv.Atoi(g[groupGID])
		if have := find(groups, g[0]); have != nil {
			have[groupMembers] = union(have[groupMembers], g[groupMembers])
			if have[groupGID] != g[groupGID] {
				moved.Groups[id] = g[0]
			}
			continue
		}
		g = slices.Clone(g)
		if usedGroups[id] {
			free, err := freeID(usedGroups, fromImage)
			if err != nil {
				return Accounts{}, Moved{}, err
			}
			moved.Groups[id] = g[0]
			g[groupGID] = strconv.Itoa(free)
			usedGroups[free] = true
		}
		groups = append(groups, g)
	}

	users, imageUsers := records(server.Passwd, passwdFields), records(image.Passwd, passwdFields)
	usedUsers, err := numbers(users, passwdUID)
	if err != nil {
		return Accounts{}, Moved{}, err
	}
	fromImage, err = numbers(imageUsers, passwdUID)
	if err != nil {
		return Accounts{}, Moved{}, err
	}
	for _, u := range imageUsers {
		id, _ := strconv.Atoi(u[passwdUID])
		if have := find(users, u[0]); have != nil {
			if have[passwdUID] != u[passwdUID] {
				moved.Users[id] = u[0]
			}
			continue
		}
		u = slices.Clone(u)
		if usedUsers[id] {
			free, err := freeID(usedUsers, fromImage)
			if err != nil {
				return Accounts{}, Moved{}, err
			}
			moved.Users[id] = u[0]
			u[passwdUID] = strconv.Itoa(free)
			usedUsers[free] = true
		}
		// The user's own group may have another number here.
		if i := slices.IndexFunc(imageGroups, func(g []string) bool { return g[groupGID] == u[passwdGID] }); i >= 0 {
			if g := find(groups, imageGroups[i][0]); g != nil {
				u[passwdGID] = g[groupGID]
			}
		}
		users = append(users, u)
	}

	gshadow := records(server.Gshadow, groupFields)
	for _, g := range records(image.Gshadow, groupFields) {
		if have := find(gshadow, g[0]); have != nil {
			have[groupMembers] = union(have[groupMembers], g[groupMembers])
			continue
		}
		gshadow = append(gshadow, g)
	}
	merged := Accounts{
		Passwd: joinRecords(users), Group: joinRecords(groups), Gshadow: joinRecords(gshadow),
		Shadow: joinRecords(addMissing(records(server.Shadow, shadowFields), records(image.Shadow, shadowFields))),
		Subuid: joinRecords(addMissing(records(server.Subuid, 3), records(image.Subuid, 3))),
		Subgid: joinRecords(addMissing(records(server.Subgid, 3), records(image.Subgid, 3))),
	}
	return merged, moved, nil
}

// addMissing adds the entries of names have doesn't hold.
func addMissing(have, more [][]string) [][]string {
	out := slices.Clone(have)
	for _, r := range more {
		if find(have, r[0]) == nil {
			out = append(out, r)
		}
	}
	return out
}

// Only returns the entries of one user: their own, their own group, and
// the groups they are in with nobody else in them. It is what a stick keeps
// of the administrator, who can then sign in even while the data pool,
// which has everyone, isn't there.
func (a Accounts) Only(name string) Accounts {
	pick := func(data []byte, fields int) []byte {
		if r := find(records(data, fields), name); r != nil {
			return joinRecords([][]string{r})
		}
		return nil
	}
	out := Accounts{
		Passwd: pick(a.Passwd, passwdFields), Shadow: pick(a.Shadow, shadowFields),
		Subuid: pick(a.Subuid, 3), Subgid: pick(a.Subgid, 3),
	}
	gid := ""
	if u := find(records(a.Passwd, passwdFields), name); u != nil {
		gid = u[passwdGID]
	}
	member := func(data []byte, own func(r []string) bool) []byte {
		var keep [][]string
		for _, r := range records(data, groupFields) {
			in := slices.Contains(strings.Split(r[groupMembers], ","), name)
			if !in && !own(r) {
				continue
			}
			r[groupMembers] = ""
			if in {
				r[groupMembers] = name
			}
			keep = append(keep, r)
		}
		return joinRecords(keep)
	}
	out.Group = member(a.Group, func(r []string) bool { return r[groupGID] == gid })
	out.Gshadow = member(a.Gshadow, func(r []string) bool { return r[0] == name })
	return out
}
