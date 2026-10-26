package shares

import (
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// sharesGroupStep makes the group every share's directory belongs to.
func sharesGroupStep() agent.Step {
	return agent.EnsureGroup.Titled("Make the group the shares' files belong to", agent.EnsureGroupInput{Name: sharesGroup, System: true})
}

// groupSteps make a share group's Linux group and say who is in it.
func groupSteps(g GroupSpec) []agent.Step {
	return []agent.Step{
		agent.EnsureGroup.Titled("Make the group "+g.Name, agent.EnsureGroupInput{Name: unixGroup(g.Name), System: true}),
		LookupGroup.Step(GroupName{Group: unixGroup(g.Name)}),
	}
}

// groupDeleteSteps remove a share group's Linux group; the deletes that
// came with it took its members out of it first.
func groupDeleteSteps(g GroupSpec) []agent.Step {
	return []agent.Step{agent.DeleteGroup.Titled("Remove the group "+g.Name, agent.NameInput{Name: unixGroup(g.Name)})}
}

// userAccount is what a share user's steps need besides the spec.
type userAccount struct {
	// Groups are the share groups there are, by ID.
	Groups map[store.ID]GroupSpec
	// Password is the user's password, resolved from its reference.
	Password string
	// SetPassword gives Samba and the WebDAV server the password again,
	// when the reference changed since they last got it.
	SetPassword bool
}

// userSteps make a share user's Linux user, with no shell, home or
// password of its own, in the shares group and its share groups, its
// Samba account once Samba is there, and its WebDAV sign-in.
func userSteps(u UserSpec, a userAccount) []agent.Step {
	groups := []string{sharesGroup}
	var steps []agent.Step
	steps = append(steps, sharesGroupStep())
	for _, id := range u.Groups {
		if g, ok := a.Groups[id]; ok {
			groups = append(groups, unixGroup(g.Name))
		}
	}
	slices.Sort(groups[1:])
	for _, g := range groups[1:] {
		// A group made in the same change, later than its member, is there
		// already when the member joins it.
		steps = append(steps, agent.EnsureGroup.Step(agent.EnsureGroupInput{Name: g, System: true}))
	}
	steps = append(steps,
		agent.EnsureUser.Titled("Make the Linux user of "+u.Name, agent.EnsureUserInput{
			Name: unixUser(u.Name), System: true, Locked: true, Home: "/nonexistent",
			Groups: groups, Comment: u.FullName,
		}),
		EnsureSambaUser.Titled("Keep the Samba account of "+u.Name, SambaUserInput{
			User: unixUser(u.Name), Password: a.Password, SetPassword: a.SetPassword, Disabled: u.Disabled,
		}),
		EnsureWebDAVUser.Titled("Keep the WebDAV sign-in of "+u.Name, WebDAVUserInput{
			User: u.Name, Password: a.Password, SetPassword: a.SetPassword, Disabled: u.Disabled,
		}),
	)
	return steps
}

// signInSteps write what every share user's sign-in shares: Samba's
// username map and the WebDAV server's groups.
func signInSteps(w world) []agent.Step {
	return []agent.Step{
		ApplyUserMap.Titled("Write Samba's username map", UserMapInput{Content: renderUserMap(w.userMap())}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: webdavDir, Mode: 0o755, Parents: true}),
		agent.WriteFile.Titled("Write the WebDAV server's groups", agent.WriteFileInput{
			Path: webdavGroupsFile, Content: renderWebDAVGroups(w), Mode: 0o640,
			Owner: system.Owner{User: "root", Group: sharesGroup},
		}),
	}
}

// userDeleteSteps remove a share user's Samba account, WebDAV sign-in and
// Linux user. The files they made stay, in the shares' group.
func userDeleteSteps(u UserSpec) []agent.Step {
	return []agent.Step{
		DeleteSambaUser.Titled("Remove the Samba account of "+u.Name, SambaUserName{User: unixUser(u.Name)}),
		DeleteWebDAVUser.Titled("Remove the WebDAV sign-in of "+u.Name, WebDAVUserName{User: u.Name}),
		agent.DeleteUser.Titled("Remove the Linux user of "+u.Name, agent.DeleteUserInput{Name: unixUser(u.Name)}),
	}
}
