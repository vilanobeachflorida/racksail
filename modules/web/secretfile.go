package web

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// SecretFileInput is a file that holds secrets: a site's environment, which
// systemd reads, or its deploy key, which git reads as the account.
type SecretFileInput struct {
	Path    string `json:"path" doc:"The file: a site's environment under Racksail's generated configuration, or a key in a site's .racksail directory"`
	Content []byte `json:"content,omitempty" doc:"The file's contents"`
	// Account owns a file in a site's directory.
	Account string `json:"account,omitempty" doc:"The account that owns a file in a site's directory"`
}

// Validate keeps secret files to where they belong.
func (in SecretFileInput) Validate() error {
	if path.Clean(in.Path) != in.Path || !path.IsAbs(in.Path) {
		return fmt.Errorf("path %q must be absolute and clean", in.Path)
	}
	if len(in.Content) > 1<<20 {
		return fmt.Errorf("a secret file holds at most 1 MiB")
	}
	switch {
	case strings.HasPrefix(in.Path, generatedDir+"/") && path.Base(in.Path) == "env" && in.Account == "":
		return nil
	case in.Account != "" && accountPattern.MatchString(in.Account):
		dir := path.Join(siteDirOf(in.Account, "x"), "..")
		rel := strings.TrimPrefix(in.Path, dir+"/")
		parts := strings.Split(rel, "/")
		if strings.HasPrefix(in.Path, dir+"/") && len(parts) == 3 && sitePattern.MatchString(parts[0]) && parts[1] == ".racksail" &&
			(parts[2] == "deploy_key" || parts[2] == "known_hosts") {
			return nil
		}
	}
	return fmt.Errorf("%s isn't where a site's secrets are kept", in.Path)
}

// WriteSecretFile writes a file of secrets. Its input is a secret, so the
// agent's audit trail keeps no hash of it, and the preview shows no
// contents.
var WriteSecretFile = agent.Register(agent.Def[SecretFileInput, agent.Result]{
	Name:      "web.WriteSecretFile",
	Summary:   "Write a site's secrets",
	Sensitive: true,
	Description: "Writes a site's environment, which holds its encrypted variables and its database's password, for systemd " +
		"to read as root, or its deploy key, for git to read as the account.",
	Effects: func(in SecretFileInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: in.Path}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SecretFileInput) (agent.Result, error) {
		owner, mode := system.Owner{}, uint32(0o600)
		root := generatedDir
		if in.Account != "" {
			owner = system.Owner{User: in.Account, Group: in.Account}
			root = path.Dir(path.Dir(in.Path))
		}
		files := env.System.Files.Beneath(root)
		if cur, err := files.ReadFile(ctx, in.Path, 1<<20); err == nil && bytes.Equal(cur, in.Content) {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: in.Path}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if err := mkdirAll(ctx, files, path.Dir(in.Path), system.Owner{}); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), files.WriteFile(ctx, in.Path, in.Content, fs.FileMode(mode), owner)
	},
})
