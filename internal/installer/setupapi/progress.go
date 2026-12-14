package setupapi

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// The wizard's steps, in the order it shows them.
const (
	StepProfile       = "profile"
	StepName          = "name"
	StepNetwork       = "network"
	StepAssistant     = "assistant"
	StepBackups       = "backups"
	StepNotifications = "notifications"
	StepStart         = "start"
)

// StepIDs are the wizard's steps in order.
var StepIDs = []string{StepProfile, StepName, StepNetwork, StepAssistant, StepBackups, StepNotifications, StepStart}

// SetupStep states.
const (
	StateTodo    = "todo"
	StateDone    = "done"
	StateSkipped = "skipped"
)

// ProgressFile is where the wizard's progress is kept in the panel's state
// directory. A server has one wizard, whichever of its admins runs it.
const ProgressFile = "setup.json"

// SetupProgress is how far the setup wizard got.
type SetupProgress struct {
	Steps      []SetupStep `json:"steps" doc:"The wizard's steps in order, with how far each got"`
	Finished   bool        `json:"finished" doc:"Whether an admin finished or closed the wizard, so the panel stops offering it"`
	FinishedAt *time.Time  `json:"finishedAt,omitempty" doc:"When the wizard was finished or closed"`
	FinishedBy string      `json:"finishedBy,omitempty" doc:"Who finished or closed it"`
}

// SetupStep is one of the wizard's steps.
type SetupStep struct {
	ID    string     `json:"id" enum:"profile,name,network,assistant,backups,notifications,start" doc:"The step: profile, name (host name and name servers), network (addresses, NAT, port 25 and reverse DNS), assistant, backups, notifications or start (a first thing to set up for each module that is on: a hosting plan, an account, a site, a mail domain, a DNS zone, a virtual machine, an app or a migration, which offers to turn migration on while it's off, or the modules when none of those is on)"`
	State string     `json:"state" enum:"todo,done,skipped" doc:"todo until someone does or skips it"`
	At    *time.Time `json:"at,omitempty" doc:"When it was last done or skipped"`
	By    string     `json:"by,omitempty" doc:"Who did or skipped it"`
}

// SetupProgressChange marks steps and finishes the wizard, or offers it again.
type SetupProgressChange struct {
	Steps    []SetupStepChange `json:"steps,omitempty" maxItems:"7" doc:"Steps to mark"`
	Finished *bool             `json:"finished,omitempty" doc:"true finishes the wizard, so the panel stops offering it; false offers it again"`
}

// SetupStepChange marks one step.
type SetupStepChange struct {
	ID    string `json:"id" enum:"profile,name,network,assistant,backups,notifications,start" doc:"The step"`
	State string `json:"state" enum:"todo,done,skipped" doc:"What became of it"`
}

// keeper keeps the progress file. Writes replace the file whole, so a
// reader never sees half of one.
type keeper struct {
	mu  sync.Mutex
	dir string
}

func (k *keeper) path() string { return filepath.Join(k.dir, ProgressFile) }

// load reads the progress, with every step in order whatever the file
// had: a step a newer version added is to do, one it dropped is gone.
func (k *keeper) load() (SetupProgress, error) {
	var saved SetupProgress
	if k.dir != "" {
		data, err := os.ReadFile(k.path())
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return SetupProgress{}, err
		default:
			if err := json.Unmarshal(data, &saved); err != nil {
				return SetupProgress{}, err
			}
		}
	}
	out := saved
	out.Steps = make([]SetupStep, 0, len(StepIDs))
	for _, id := range StepIDs {
		step := SetupStep{ID: id, State: StateTodo}
		if i := slices.IndexFunc(saved.Steps, func(s SetupStep) bool { return s.ID == id }); i >= 0 && validState(saved.Steps[i].State) {
			step = saved.Steps[i]
		}
		out.Steps = append(out.Steps, step)
	}
	return out, nil
}

// apply makes a change to the progress, as by who at now.
func apply(p *SetupProgress, c SetupProgressChange, by string, now time.Time) {
	for _, sc := range c.Steps {
		for i := range p.Steps {
			if p.Steps[i].ID != sc.ID {
				continue
			}
			p.Steps[i] = SetupStep{ID: sc.ID, State: sc.State}
			if sc.State != StateTodo {
				at := now
				p.Steps[i].At, p.Steps[i].By = &at, by
			}
		}
	}
	if c.Finished != nil {
		p.Finished = *c.Finished
		p.FinishedAt, p.FinishedBy = nil, ""
		if p.Finished {
			at := now
			p.FinishedAt, p.FinishedBy = &at, by
		}
	}
}

// update applies a change and saves the progress, and returns the
// progress before and after.
func (k *keeper) update(c SetupProgressChange, by string, now time.Time) (before, after SetupProgress, err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if before, err = k.load(); err != nil {
		return SetupProgress{}, SetupProgress{}, err
	}
	if k.dir == "" {
		return SetupProgress{}, SetupProgress{}, errors.New("the panel has no state directory to keep the wizard's progress in")
	}
	after = before
	after.Steps = slices.Clone(before.Steps)
	apply(&after, c, by, now)
	if err := k.save(after); err != nil {
		return SetupProgress{}, SetupProgress{}, err
	}
	return before, after, nil
}

// save replaces the progress file.
func (k *keeper) save(p SetupProgress) error {
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(k.dir, ".setup-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), k.path())
}

func validState(s string) bool {
	return s == StateTodo || s == StateDone || s == StateSkipped
}

func validStep(id string) bool { return slices.Contains(StepIDs, id) }
