package files

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"golang.org/x/crypto/ssh"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// SessionList is a page of the terminal log.
type SessionList struct {
	Sessions []TerminalSession `json:"sessions" doc:"Terminals opened, the latest first"`
	// Before continues the list with older sessions.
	Before string `json:"before,omitempty" doc:"Pass as before to list older sessions; empty when there are none"`
}

type sessionListOutput struct{ Body SessionList }

type sessionsQuery struct {
	Account store.ID `query:"account" doc:"Only the shells of this account"`
	Kind    string   `query:"kind" enum:"root,account," doc:"Only the server's sign-in prompts, or only accounts' shells"`
	Before  string   `query:"before" maxLength:"40" doc:"Only sessions that started before this time, as before in the last page said"`
	Limit   int      `query:"limit" minimum:"0" maximum:"500" doc:"How many sessions to list; 100 when left out"`
}

// Transcript is what a root terminal showed.
type Transcript struct {
	Session TerminalSession `json:"session" doc:"The terminal"`
	// Data is what it showed, terminal codes and all, to replay in a
	// terminal.
	Data []byte `json:"data" doc:"What it showed, base64-encoded, with the terminal's own codes, to replay in a terminal"`
}

type transcriptOutput struct{ Body Transcript }

type sessionInput struct {
	Session string `path:"session" maxLength:"64" doc:"The terminal's session"`
}

func (m *Module) registerSessions(a huma.API) {
	list := huma.Operation{
		OperationID: "listFilesTerminalSessions", Method: http.MethodGet, Path: api.Prefix + "/files/terminal-sessions", Tags: []string{tag}, Security: api.Protected,
		Summary: "List the terminals opened",
		Description: "Lists the terminals people opened in the panel, the latest first: who, from where, when, for how long and why they closed. " +
			"The server's admins see every one; others see those of the accounts they name.",
	}
	api.Describe(&list, api.Info{Operation: "terminal log", Permission: string(PermSessions), Risk: store.RiskRead})
	huma.Register(a, list, func(ctx context.Context, in *sessionsQuery) (*sessionListOutput, error) {
		svc := m.services()
		q := sessionQuery{Limit: in.Limit}
		if in.Before != "" {
			t, err := time.Parse(time.RFC3339Nano, in.Before)
			if err != nil {
				return nil, i18n.Invalid(i18n.Field("before", i18n.ErrBadValue, "reason", "use the time the last page gave"))
			}
			q.Before = t
		}
		actor, err := api.Actor(ctx)
		if err != nil {
			return nil, err
		}
		everyone := svc.Authorizer.Authorize(ctx, actor, PermSessions, auth.Target{Scope: store.ServerScope()}) == nil
		switch {
		case in.Account != "":
			if _, err := m.accountFor(ctx, svc, in.Account, PermSessions); err != nil {
				return nil, err
			}
			q.Accounts = []store.ID{in.Account}
		case everyone:
			q.All = true
		default:
			// Without an account, the log is the server's admins'.
			if err := api.Authorize(ctx, svc.Authorizer, PermSessions, auth.Target{Scope: store.ServerScope()}); err != nil {
				return nil, err
			}
		}
		sessions, err := m.sessionLog().List(ctx, q)
		if err != nil {
			return nil, err
		}
		out := SessionList{Sessions: []TerminalSession{}}
		for _, s := range sessions {
			if in.Kind != "" && s.Kind != in.Kind {
				continue
			}
			if s.Kind == terminalRoot && !everyone {
				continue
			}
			out.Sessions = append(out.Sessions, s)
		}
		if len(sessions) == limitOf(in.Limit) && len(sessions) > 0 {
			out.Before = sessions[len(sessions)-1].Started.Format(time.RFC3339Nano)
		}
		return &sessionListOutput{Body: out}, nil
	})

	get := huma.Operation{
		OperationID: "getFilesTerminalTranscript", Method: http.MethodGet, Path: api.Prefix + "/files/terminal-sessions/{session}/transcript", Tags: []string{tag}, Security: api.Protected,
		Summary:     "Read what a root terminal showed",
		Description: "Answers with what a terminal at the server's sign-in prompt showed, up to 4 MiB, to replay in a terminal. Only the server's admins read it.",
	}
	api.Describe(&get, api.Info{Operation: "terminal transcript", Permission: string(PermSessions), Risk: store.RiskRead})
	huma.Register(a, get, func(ctx context.Context, in *sessionInput) (*transcriptOutput, error) {
		svc := m.services()
		if err := api.Authorize(ctx, svc.Authorizer, PermSessions, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		s, err := m.sessionLog().Get(ctx, in.Session)
		if err != nil {
			return nil, err
		}
		data, err := m.sessionLog().Transcript(ctx, in.Session)
		if err != nil {
			return nil, err
		}
		if data == nil {
			data = []byte{}
		}
		return &transcriptOutput{Body: Transcript{Session: s, Data: data}}, nil
	})
}

// KeyInfo is an SSH key that signs in to an account.
type KeyInfo struct {
	// Source is where the key comes from: a person's profile, the shell's
	// own keys or an SFTP user.
	Source string `json:"source" enum:"person,shell,sftp" doc:"Where the key comes from: a person's own profile, the shell's further keys, or an SFTP user"`
	// Owner is the person or the SFTP user the key belongs to, or the
	// shell access for its own keys.
	Owner     store.ID `json:"owner" doc:"The person, SFTP user or shell access the key belongs to"`
	OwnerName string   `json:"ownerName" doc:"Who the key belongs to, as people know them"`
	// Login is the name the key signs in as.
	Login       string `json:"login" doc:"The name the key signs in as"`
	Name        string `json:"name" doc:"What the key is for"`
	Type        string `json:"type" doc:"The key's algorithm, such as ssh-ed25519"`
	Fingerprint string `json:"fingerprint" doc:"The SHA256 fingerprint ssh-keygen -l shows"`
	// Active says the key signs in now: its login is set up and its
	// owner may sign in.
	Active bool `json:"active" doc:"Whether the key signs in now"`
}

// AccountKeys lists the SSH keys that sign in to an account.
type AccountKeys struct {
	Keys []KeyInfo `json:"keys" doc:"The keys, by who they belong to"`
}

type keysOutput struct{ Body AccountKeys }

func (m *Module) registerKeys(a huma.API) {
	op := huma.Operation{
		OperationID: "listFilesSSHKeys", Method: http.MethodGet, Path: api.Prefix + "/files/accounts/{account}/ssh-keys", Tags: []string{tag}, Security: api.Protected,
		Summary: "List the SSH keys that sign in to an account",
		Description: "Lists every SSH key that signs in to an account: those of the people its shell access lists, from their own profiles, the " +
			"shell's further keys, and its SFTP users' keys, with what each signs in as and whether it does now.",
	}
	api.Describe(&op, api.Info{Kind: kindSFTPUser, Operation: "ssh keys", Permission: "files.sftp_user.read", Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *AccountParam) (*keysOutput, error) {
		svc := m.services()
		acct, err := m.accountFor(ctx, svc, in.Account, auth.KindPermission(kindSFTPUser, "read"))
		if err != nil {
			return nil, err
		}
		actor, err := api.Actor(ctx)
		if err != nil {
			return nil, err
		}
		out := AccountKeys{Keys: []KeyInfo{}}
		scope := store.AccountScope(acct.ID)
		add := func(k KeyInfo, line string) {
			pub, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
			if err != nil {
				return
			}
			if k.Name == "" {
				k.Name = comment
			}
			k.Type, k.Fingerprint = pub.Type(), ssh.FingerprintSHA256(pub)
			out.Keys = append(out.Keys, k)
		}
		users, _, err := SFTPUser.List(ctx, svc.Store, store.Query{Kind: kindSFTPUser, Scope: &scope, Limit: 1000})
		if err != nil {
			return nil, err
		}
		held := m.suspended(ctx, svc.Store, acct.ID)
		for _, u := range users {
			if u.Deleted() {
				continue
			}
			for _, k := range u.Spec.SSHKeys {
				add(KeyInfo{Source: "sftp", Owner: u.ID, OwnerName: u.Spec.Name, Login: loginOf(acct.Spec.Slug, u.Spec.Name), Name: k.Name,
					Active: !held && !u.Spec.Disabled && u.Status.Phase == store.PhaseReady}, k.PublicKey)
			}
		}
		if svc.Authorizer.Authorize(ctx, actor, auth.KindPermission(kindShell, "read"), auth.Target{Scope: scope}) == nil {
			if sh, err := m.shellOf(ctx, svc.Store, acct.ID); err == nil && sh.Spec.SSH {
				login := loginOf(acct.Spec.Slug, shellLoginName)
				ready := !held && sh.Status.Phase == store.PhaseReady
				for _, k := range sh.Spec.Keys {
					add(KeyInfo{Source: "shell", Owner: sh.ID, OwnerName: login, Login: login, Name: k.Name, Active: ready}, k.PublicKey)
				}
				for _, id := range sh.Spec.People {
					u, err := identity.UserKind.Get(ctx, svc.Store, id)
					if err != nil || u.Deleted() {
						continue
					}
					allowed := !u.Spec.Disabled && m.maySignIn(ctx, svc, u, scope)
					name := u.Spec.Name
					if name == "" {
						name = u.Spec.Username
					}
					for _, k := range u.Spec.SSHKeys {
						add(KeyInfo{Source: "person", Owner: u.ID, OwnerName: name, Login: login, Name: k.Name, Active: ready && allowed}, k.PublicKey)
					}
				}
			}
		}
		sort.SliceStable(out.Keys, func(i, j int) bool {
			if out.Keys[i].Source != out.Keys[j].Source {
				return out.Keys[i].Source < out.Keys[j].Source
			}
			return strings.ToLower(out.Keys[i].OwnerName) < strings.ToLower(out.Keys[j].OwnerName)
		})
		return &keysOutput{Body: out}, nil
	})
}
