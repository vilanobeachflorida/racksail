package remote

import (
	"context"
	"fmt"
	"path"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// MaxWriteBytes is the most a file written into a staging directory
// whole holds: what a source works out rather than copies, such as a
// certificate's chain, is small.
const MaxWriteBytes = 1 << 20

// WriteStagedInput writes a file a source worked out into a migration's
// staging directory.
type WriteStagedInput struct {
	Dest string `json:"dest" doc:"The file to write, in a migration's staging directory"`
	Data []byte `json:"data" doc:"What it holds, up to 1 MiB"`
}

// Validate implements agent.Input.
func (in WriteStagedInput) Validate() error {
	if err := checkStaging(in.Dest); err != nil {
		return err
	}
	if path.Dir(in.Dest) == StagingRoot {
		return fmt.Errorf("%s isn't in a migration's staging directory", in.Dest)
	}
	if len(in.Data) > MaxWriteBytes {
		return fmt.Errorf("a file written whole holds up to %d bytes", MaxWriteBytes)
	}
	return nil
}

// WriteStaged writes a file a source worked out into a migration's
// staging directory.
var WriteStaged = agent.Register(agent.Def[WriteStagedInput, agent.Result]{
	Name:    "migration.WriteStaged",
	Summary: "Write a file a source worked out into a migration's staging directory",
	Description: "Writes a small file a source works out rather than copies, such as a certificate's chain joined from the files " +
		"a panel keeps it in, into a migration's staging directory as the migration's own user, making the directories above it, " +
		"through a view that follows no link, and replacing what was there.",
	Effects: func(in WriteStagedInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: in.Dest}}
	},
	Run: func(ctx context.Context, env *agent.Env, in WriteStagedInput) (agent.Result, error) {
		effects := []system.Effect{{Type: system.EffectFile, Action: "write", Target: in.Dest}}
		if env.Check {
			return agent.Result{Changed: true, Effects: effects}, nil
		}
		files := env.System.Files.Beneath(StagingRoot)
		if err := stagingParents(ctx, files, in.Dest); err != nil {
			return agent.Result{}, err
		}
		if err := files.WriteFile(ctx, in.Dest, in.Data, 0o600, system.Owner{User: User}); err != nil {
			return agent.Result{}, err
		}
		return agent.Result{Changed: true, Effects: effects}, nil
	},
})

// WriteFile writes data to dest, a file in a migration's staging
// directory.
func WriteFile(ctx context.Context, client agent.Client, owner store.ID, dest string, data []byte) error {
	_, err := WriteStaged.Call(ctx, client, WriteStagedInput{Dest: dest, Data: data}, agent.CallOptions{Owner: owner})
	return err
}
