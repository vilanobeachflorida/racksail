package mail

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
)

// exportRoot is where the mail tool writes a mailbox it exports, as the
// mail service's user, before the agent copies it where it was asked to.
// The tool can't reach directories only root may enter, such as an
// archive's.
const exportRoot = mailauth.StateDir + "/export"

// ExportMaildirInput exports a mailbox.
type ExportMaildirInput struct {
	Address string `json:"address" doc:"The mailbox to export"`
	Dir     string `json:"dir" doc:"An empty directory the Maildir is written into"`
}

// Validate implements agent.Input.
func (in ExportMaildirInput) Validate() error {
	if !mailauth.ValidAddress(in.Address) {
		return fmt.Errorf("%q isn't a mailbox's address", in.Address)
	}
	if !path.IsAbs(in.Dir) || path.Clean(in.Dir) != in.Dir || in.Dir == "/" {
		return fmt.Errorf("export into an absolute, clean directory, not %q", in.Dir)
	}
	return nil
}

// ExportMaildir writes a mailbox's mail as a Maildir++, for backups and
// the account archive.
var ExportMaildir = agent.Register(agent.Def[ExportMaildirInput, Copy]{
	Name:    "mail.ExportMaildir",
	Summary: "Export a mailbox as a Maildir",
	Description: "Has the mail tool write a mailbox's folders and messages, with their flags and dates, as a Maildir++ in a directory of " +
		"the mail service's, then copies it into the directory asked for, file by file without following links.",
	Effects: func(in ExportMaildirInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: in.Dir, Detail: in.Address + "'s mail"}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ExportMaildirInput) (Copy, error) {
		var out Copy
		if env.Check {
			return out, nil
		}
		var b [8]byte
		_, _ = rand.Read(b[:])
		staging := exportRoot + "/" + hex.EncodeToString(b[:])
		for _, d := range []agent.EnsureDirInput{
			{Path: exportRoot, Mode: 0o700, Owner: ownerService},
			{Path: staging, Mode: 0o700, Owner: ownerService},
		} {
			if _, err := invoke[agent.Result](ctx, env, agent.EnsureDir, d); err != nil {
				return out, err
			}
		}
		defer func() {
			_, _ = invoke[agent.Result](context.WithoutCancel(ctx), env, agent.RemovePath, agent.RemovePathInput{Path: staging, Recursive: true})
		}()
		resp, err := runTool(ctx, env, mailauth.VerbExportMaildir, mailauth.ToolRequest{Address: in.Address, Dir: staging}, copyTimeout)
		if err != nil {
			return out, err
		}
		out.Copied, out.Folders = resp.Appended, resp.Folders
		if _, err := invoke[agent.Result](ctx, env, agent.EnsureDir, agent.EnsureDirInput{Path: in.Dir, Mode: 0o750, Parents: true}); err != nil {
			return out, err
		}
		return out, copyTree(ctx, env, staging, in.Dir, 0)
	},
})

// copyTree copies the directories and regular files under src to dst,
// leaving out anything else, such as links.
func copyTree(ctx context.Context, env *agent.Env, src, dst string, depth int) error {
	if depth > 16 {
		return fmt.Errorf("%s nests too deep", src)
	}
	list, err := invoke[agent.DirListing](ctx, env, agent.ListDir, agent.PathInput{Path: src})
	if err != nil {
		return err
	}
	for _, e := range list.Entries {
		name := path.Base(e.Path)
		if name == "" || strings.HasPrefix(name, "..") || name == "." {
			continue
		}
		to := dst + "/" + name
		switch {
		case e.IsDir():
			if _, err := invoke[agent.Result](ctx, env, agent.EnsureDir, agent.EnsureDirInput{Path: to, Mode: 0o750}); err != nil {
				return err
			}
			if err := copyTree(ctx, env, e.Path, to, depth+1); err != nil {
				return err
			}
		case e.Mode.IsRegular():
			f, err := invoke[agent.FileContent](ctx, env, agent.ReadFile, agent.ReadFileInput{Path: e.Path, MaxBytes: maxMessage})
			if err != nil {
				return err
			}
			if _, err := invoke[agent.Result](ctx, env, agent.WriteFile, agent.WriteFileInput{Path: to, Content: f.Content, Mode: 0o640}); err != nil {
				return err
			}
		}
	}
	return nil
}
