package files

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// counters are the module's own metrics since the panel started.
type counters struct {
	mu          sync.Mutex
	terminals   map[string]int64
	uploads     int64
	uploadBytes int64
}

func (c *counters) opened(kind string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.terminals == nil {
		c.terminals = map[string]int64{}
	}
	c.terminals[kind]++
}

func (c *counters) uploaded(bytes int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.uploads++
	c.uploadBytes += bytes
}

func (c *counters) samples() []capabilities.MetricSample {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []capabilities.MetricSample{
		{Name: "racksail_files_uploads_total", Help: "Files uploaded through the file manager.", Counter: true, Value: float64(c.uploads)},
		{Name: "racksail_files_upload_bytes_total", Help: "Bytes uploaded through the file manager.", Counter: true, Value: float64(c.uploadBytes)},
	}
	for _, kind := range []string{terminalRoot, terminalAccount} {
		out = append(out, capabilities.MetricSample{Name: "racksail_files_terminals_opened_total", Help: "Terminals opened in the panel.", Counter: true,
			Labels: map[string]string{"kind": kind}, Value: float64(c.terminals[kind])})
	}
	return out
}

// SSHStatus is what the SSH server says of itself.
type SSHStatus struct {
	Active bool `json:"active" doc:"Whether the SSH server runs"`
	// Problem is what its own check of its settings says, when they don't
	// pass it.
	Problem string `json:"problem,omitempty" doc:"What the SSH server's check of its settings says, when they don't pass"`
	Logins  int    `json:"logins" doc:"How many logins of accounts Racksail keeps"`
}

// CheckSSH asks the SSH server whether it runs and takes its settings.
var CheckSSH = agent.Register(agent.Def[agent.Empty, SSHStatus]{
	Name:     "files.CheckSSH",
	Summary:  "Check the SSH server",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in agent.Empty) (SSHStatus, error) {
		var out SSHStatus
		logins, err := env.System.Logins.List(ctx, "")
		if err != nil {
			return out, err
		}
		out.Logins = len(logins)
		if st, err := env.System.Units.Status(ctx, sshUnit); err == nil {
			out.Active = st.Active()
		}
		if err := testSSHSettings(ctx, env); err != nil {
			out.Problem = err.Error()
		}
		return out, nil
	},
})

// HealthChecks implements modules.HealthProvider: the SSH server runs and
// takes its settings while accounts have logins, and no SFTP user or shell
// failed.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{
		{
			Name: "ssh",
			Check: func(ctx context.Context, svc *modules.Services) error {
				st, err := CheckSSH.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
				if err != nil {
					return err
				}
				switch {
				case st.Logins == 0:
					return nil
				case !st.Active:
					return fmt.Errorf("the SSH server isn't running, so %d logins can't sign in", st.Logins)
				case st.Problem != "":
					return fmt.Errorf("%s", st.Problem)
				}
				return nil
			},
		},
		{
			Name: "logins",
			Check: func(ctx context.Context, svc *modules.Services) error {
				var failing []string
				for _, kind := range []string{kindSFTPUser, kindShell} {
					if err := eachKind(ctx, svc.Store, kind, func(r *store.Resource) {
						if r.Status == nil {
							return
						}
						var st store.Status
						if obj, err := SFTPUser.Decode(r); err == nil && kind == kindSFTPUser {
							st = obj.Status.Status
						} else if obj, err := Shell.Decode(r); err == nil && kind == kindShell {
							st = obj.Status.Status
						}
						if st.Phase == store.PhaseFailed {
							failing = append(failing, string(r.ID))
						}
					}); err != nil {
						return err
					}
				}
				if len(failing) > 0 {
					return fmt.Errorf("logins that failed: %s", strings.Join(failing, ", "))
				}
				return nil
			},
		},
	}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: kindSFTPUser, Description: "Someone who reaches one folder of an account's files over SFTP, signing in as the account's short name, a dash and the user's name, " +
			"with a password, set through the change's secrets, or SSH keys, which the account's plan must include. readOnly lets them only read; disabled keeps them out. " +
			"There is no FTP.",
			Examples: []string{"Give the designer SFTP access to sites/example.com", "Let the photographer upload to uploads/photos with this SSH key", "Make the backup user read-only", "Turn off the designer's SFTP access"}},
		{Kind: kindSFTPUser, Action: "disconnect", Description: "Ends the SFTP sessions the user has open now, as after changing its password.",
			Examples: []string{"Disconnect the designer's SFTP sessions"}},
		{Kind: kindShell, Description: "A shell in an account's sandbox, as its user, in the panel's terminal and, with ssh, over SSH as the account's short name and -shell for the " +
			"people listed, with the keys of their own profiles, and the further keys. The plan must include shell access, and SSH keys for SSH. Open the terminal with openFilesTerminal.",
			Examples: []string{"Turn on shell access for acme", "Let Ada sign in to acme's shell over SSH", "Add this deploy key to acme's shell"}},
		{Kind: kindShell, Action: "disconnect", Description: "Ends the SSH sessions open to the account's shell now.",
			Examples: []string{"Disconnect everyone from acme's shell"}},
		{Kind: account.Kind.Name(), Description: "An account's files are read and changed with the file manager's operations as the account's own user: listFilesEntries, " +
			"readFilesContent, saveFilesContent, searchFiles, moveFiles, copyFiles, renameFilesEntry, trashFiles and restoreFilesTrash, compressFiles and extractFiles, " +
			"changeFilesPermissions, and diffFilesVersion to compare a file with its last snapshot. Deleting puts files in the trash.",
			Examples: []string{"What changed in wp-config.php since the last snapshot?", "Find files that mention base64_decode in sites/example.com", "Zip the uploads folder", "Restore index.php from the trash"}},
	}
}

// Backups implements modules.BackupProvider: an SFTP user's data is the
// folder it is kept to, without the trash; shell access keeps nothing but
// its settings.
func (m *Module) Backups() []capabilities.Backup {
	return []capabilities.Backup{{
		Kind: kindSFTPUser,
		Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
			obj, err := SFTPUser.Decode(r)
			if err != nil {
				return nil, err
			}
			svc := m.services()
			if svc == nil {
				return nil, fmt.Errorf("files: the panel's services aren't there yet")
			}
			slug, err := slugOf(ctx, svc.Store, obj.Scope)
			if err != nil {
				return nil, err
			}
			dir, err := cleanDir(obj.Spec.Directory)
			if err != nil {
				return nil, err
			}
			if dir == "" {
				return []string{system.AccountDir(slug)}, nil
			}
			return []string{system.AccountDir(slug) + "/" + dir}, nil
		},
		Exclude: []string{trashDir, trashDir + "/*"},
	}}
}
