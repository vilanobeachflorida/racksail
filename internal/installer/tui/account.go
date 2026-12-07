package tui

import (
	"errors"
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
	user := text("username", m.t("installer.account.login"), "admin", 32)
	pw := secret("password", m.t("installer.account.password"))
	pw.note = func() string {
		if pw.input.Value() == "" {
			return m.st.dim(m.t("installer.account.password_empty"))
		}
		score, problem := installer.Strength(m.words(), pw.input.Value(), user.value())
		return m.st.meter(m.words(), score, problem)
	}
	confirm := secret("confirm", m.t("installer.account.confirm"))
	confirm.shown = func() bool { return pw.input.Value() != "" }
	key := text("sshkey", m.t("installer.account.ssh_key"), m.t("installer.account.ssh_key_placeholder"), 16<<10)
	gh := text("github", m.t("installer.account.github"), m.t("installer.account.github_placeholder"), 39)
	host := text("hostname", m.t("installer.account.hostname"), "racksail", 253)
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

func (*accountScreen) title(m *Model) string { return m.t("installer.account.title") }
func (*accountScreen) help(m *Model) string  { return m.t("installer.account.help") }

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
		return f.fail("username", m.t("installer.account.login_rule"))
	case agent.ReservedName(user):
		return f.fail("username", m.t("installer.account.login_reserved", "login", user))
	case pw != "" && pw != confirm:
		return f.fail("confirm", m.t("installer.account.passwords_differ"))
	case gh != "" && !githubName.MatchString(gh):
		return f.fail("github", m.t("installer.account.github_invalid"))
	case host != "" && !hostnameRule.MatchString(host):
		return f.fail("hostname", m.t("installer.account.hostname_rule"))
	case pw == "" && key == "" && gh == "":
		return f.fail("password", m.t("installer.account.no_way_in"))
	}
	if pw != "" {
		if score, problem := installer.Strength(m.words(), pw, user); score == 0 {
			return f.fail("password", m.t("installer.account.weak", "problem", problem))
		}
	}
	var keys []string
	if key != "" {
		parsed, err := installer.ParseAuthorizedKeys([]byte(key), "")
		if err != nil || len(parsed) != 1 {
			return f.fail("sshkey", m.t("installer.account.ssh_key_invalid"))
		}
		// The key keeps its comment, which says whose it is.
		keys = []string{strings.Join(strings.Fields(key), " ")}
	}
	s.busy = true
	s.status = m.t("installer.account.getting_ready")
	if gh != "" {
		s.status = m.t("installer.account.fetching", "login", gh)
	}
	noKeys := m.t("installer.account.github_no_keys", "login", gh)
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
				return accountReadyMsg{field: "github", err: errors.New(noKeys)}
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
	b.WriteString(wrap(m.t("installer.account.intro"), 76))
	b.WriteString("\n\n")
	b.WriteString(s.form.view(m.st))
	if s.status != "" {
		b.WriteString("\n" + s.status + "\n")
	}
	return b.String()
}
