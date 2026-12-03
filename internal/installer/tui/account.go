package tui

import (
	"fmt"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

var (
	loginName    = lazyregexp.New(`^[a-z][a-z0-9_-]{0,31}$`)
	hostnameRule = lazyregexp.New(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)
	githubName   = lazyregexp.New(`^[A-Za-z0-9](?:[A-Za-z0-9]|-[A-Za-z0-9]){0,38}$`)
)

// accountScreen asks for the admin's login, password and SSH keys, and the
// server's name.
type accountScreen struct {
	form   form
	status string
	busy   bool
}

func newAccountScreen(m *Model) *accountScreen {
	s := &accountScreen{}
	user := text("username", "Admin's login", "admin", 32)
	pw := secret("password", "Password")
	pw.note = func() string {
		if pw.input.Value() == "" {
			return m.st.dim("leave it empty to sign in with SSH keys alone")
		}
		return m.st.meter(installer.Strength(pw.input.Value(), user.value()))
	}
	confirm := secret("confirm", "Password again")
	confirm.shown = func() bool { return pw.input.Value() != "" }
	key := text("sshkey", "SSH public key", "ssh-ed25519 AAAA… (optional)", 16<<10)
	gh := text("github", "GitHub keys of", "a GitHub login (optional)", 39)
	host := text("hostname", "Server's name", "racksail", 253)
	s.form.fields = []*field{user, pw, confirm, key, gh, host}
	a := m.answers.Account
	user.set(a.Username)
	if len(a.SSHKeys) > 0 {
		key.set(a.SSHKeys[0])
	}
	gh.set(a.GitHubKeys)
	host.set(m.answers.Hostname)
	return s
}

func (*accountScreen) title() string { return "Account" }
func (*accountScreen) help() string  { return "↑↓ move · Enter next · Esc back" }

func (s *accountScreen) focus() tea.Cmd { return s.form.focusField() }

// accountReadyMsg carries the account once its password is hashed and its
// GitHub keys are fetched.
type accountReadyMsg struct {
	account  installer.Account
	hostname string
	field    string
	err      error
}

func (s *accountScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case accountReadyMsg:
		s.busy, s.status = false, ""
		if msg.err != nil {
			return nil, s.form.fail(msg.field, msg.err.Error())
		}
		m.answers.Account, m.answers.Hostname = msg.account, msg.hostname
		return nil, m.go2(newReviewScreen(m))
	case tea.KeyMsg:
		if s.busy {
			return nil, nil
		}
		if msg.String() == "esc" {
			return nil, m.goBack()
		}
	}
	cmd, submit := s.form.update(msg)
	if !submit {
		return nil, cmd
	}
	return nil, s.submit(m)
}

// submit checks the form and, when it is right, hashes the password and
// fetches the GitHub keys away from the screen's loop.
func (s *accountScreen) submit(m *Model) tea.Cmd {
	f := &s.form
	f.clearErrors()
	user, pw, confirm := f.value("username"), f.get("password").input.Value(), f.get("confirm").input.Value()
	key, gh, host := f.value("sshkey"), f.value("github"), strings.ToLower(f.value("hostname"))
	switch {
	case !loginName.MatchString(user):
		return f.fail("username", "A login is lowercase letters, digits, - and _, starting with a letter.")
	case agent.ReservedName(user):
		return f.fail("username", fmt.Sprintf("%s belongs to the system; choose another login.", user))
	case pw != "" && pw != confirm:
		return f.fail("confirm", "The two passwords differ.")
	case gh != "" && !githubName.MatchString(gh):
		return f.fail("github", "That isn't a GitHub login.")
	case host != "" && !hostnameRule.MatchString(host):
		return f.fail("hostname", "A name is lowercase letters, digits and hyphens, with dots between its parts.")
	case pw == "" && key == "" && gh == "":
		return f.fail("password", "Give a password, an SSH key or a GitHub login, or the admin can't sign in.")
	}
	if pw != "" {
		if score, problem := installer.Strength(pw, user); score == 0 {
			return f.fail("password", "Choose a stronger password: "+problem+".")
		}
	}
	var keys []string
	if key != "" {
		parsed, err := installer.ParseAuthorizedKeys([]byte(key), "")
		if err != nil || len(parsed) != 1 {
			return f.fail("sshkey", "That isn't an SSH public key; paste the one line of your .pub file.")
		}
		// The key keeps its comment, which says whose it is.
		keys = []string{strings.Join(strings.Fields(key), " ")}
	}
	s.busy = true
	s.status = "Getting the account ready…"
	if gh != "" {
		s.status = "Fetching " + gh + "'s keys from GitHub…"
	}
	return func() tea.Msg {
		a := installer.Account{Username: user, SSHKeys: keys}
		if pw != "" {
			hash, err := installer.HashPassword(pw)
			if err != nil {
				return accountReadyMsg{field: "password", err: err}
			}
			a.PasswordHash = hash
		}
		if gh != "" {
			fetched, err := m.env.GitHubKeys(m.ctx, gh)
			if err != nil {
				return accountReadyMsg{field: "github", err: err}
			}
			if len(fetched) == 0 && a.PasswordHash == "" && len(a.SSHKeys) == 0 {
				return accountReadyMsg{field: "github", err: fmt.Errorf("the GitHub account %s has no SSH keys, and the admin has no other way to sign in", gh)}
			}
			for _, k := range fetched {
				if !slices.ContainsFunc(a.SSHKeys, func(have string) bool { return strings.Fields(have)[1] == strings.Fields(k)[1] }) {
					a.SSHKeys = append(a.SSHKeys, k)
				}
			}
		}
		return accountReadyMsg{account: a, hostname: host}
	}
}

func (s *accountScreen) view(m *Model) string {
	var b strings.Builder
	b.WriteString(wrap("The admin signs in to the server over SSH and becomes the panel's first admin, with the same password and keys, which follow the panel's rules.", 76))
	b.WriteString("\n\n")
	b.WriteString(s.form.view(m.st))
	if s.status != "" {
		b.WriteString("\n" + s.status + "\n")
	}
	return b.String()
}
