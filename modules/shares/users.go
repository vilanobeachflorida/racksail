package shares

import (
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// sharesGroupStep makes the group every share's directory belongs to.
func sharesGroupStep() agent.Step {
	return agent.EnsureGroup.Step(agent.EnsureGroupInput{Name: sharesGroup, System: true})
}

// groupSteps make a share group's Linux group.
func groupSteps(g GroupSpec) []agent.Step {
	return []agent.Step{agent.EnsureGroup.Step(agent.EnsureGroupInput{Name: unixGroup(g.Name), System: true})}
}

// groupDeleteSteps remove a share group's Linux group; its members' own
// steps already took them out of it.
func groupDeleteSteps(g GroupSpec) []agent.Step {
	return []agent.Step{agent.DeleteGroup.Step(agent.NameInput{Name: unixGroup(g.Name)})}
}

// userAccount is what a share user's steps need besides the spec.
type userAccount struct {
	// Groups are the share groups there are, by ID.
	Groups map[store.ID]GroupSpec
	// Password is the user's password, resolved from its reference.
	Password string
	// SetPassword gives Samba the password again, when the reference
	// changed since Samba last got it.
	SetPassword bool
	// Samba is whether Samba is installed, so the user gets an account in
	// its password database.
	Samba bool
}

// userSteps make a share user's Linux user, with no shell, home or
// password of its own, in the shares group and its share groups, and its
// Samba account.
func userSteps(u UserSpec, a userAccount) []agent.Step {
	groups := []string{sharesGroup}
	for _, id := range u.Groups {
		if g, ok := a.Groups[id]; ok {
			groups = append(groups, unixGroup(g.Name))
		}
	}
	slices.Sort(groups[1:])
	steps := []agent.Step{
		sharesGroupStep(),
		agent.EnsureUser.Step(agent.EnsureUserInput{
			Name: unixUser(u.Name), System: true, Locked: true, Home: "/nonexistent",
			Groups: groups, Comment: u.FullName,
		}),
	}
	if a.Samba {
		steps = append(steps, EnsureSambaUser.Step(SambaUserInput{
			User: unixUser(u.Name), Password: a.Password, SetPassword: a.SetPassword, Disabled: u.Disabled,
		}))
	}
	return steps
}

// userDeleteSteps remove a share user's Samba account and Linux user. The
// files they made stay, owned by their user ID.
func userDeleteSteps(u UserSpec, samba bool) []agent.Step {
	var steps []agent.Step
	if samba {
		steps = append(steps, DeleteSambaUser.Step(SambaUserName{User: unixUser(u.Name)}))
	}
	return append(steps, agent.DeleteUser.Step(agent.DeleteUserInput{Name: unixUser(u.Name)}))
}
