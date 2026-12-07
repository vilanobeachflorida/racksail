package capabilities

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Plans is hosting.plans: the hosting plan an account is on, as the
// modules that offer what a plan decides read it. The hosting module
// enforces the plan's limits and the account's slice itself; the rest of
// the plan is the business of the module that offers it: web holds sites
// to the plan's features and isolation, files gives shell access and SSH
// keys only on plans that include them, and backups follows the plan's
// backup policy. Without the hosting module no account is on a plan, and
// nothing is held back.
var Plans = Define[AccountPlans](Info{
	Name: "hosting.plans", Title: "Hosting plans",
	Description: "Says which hosting plan an account is on and what it gives the account: its limits, shell access, isolation, a dedicated address, its backup policy and the features it turns on.",
})

// AccountPlans says what accounts' plans give them.
type AccountPlans interface {
	// Plan returns what the plan an account is on gives it, going by what
	// rd holds, so a change set that moves the account to another plan is
	// checked against the new one. has is false for an account without
	// hosting, which no plan holds back.
	Plan(ctx context.Context, rd store.Reader, acct store.ID) (p AccountPlan, has bool, err error)
}

// PlanIsolation is how strongly an account is kept apart from others.
type PlanIsolation string

// Isolation levels, from the lightest.
const (
	// IsolationSandbox runs the account's processes as sandboxed services.
	IsolationSandbox PlanIsolation = "sandbox"
	// IsolationContainer runs them in containers, rootless Podman of the
	// account's own, and nothing of the account's in sandboxed services.
	IsolationContainer PlanIsolation = "container"
	// IsolationVM runs them in an Incus system container or VM.
	IsolationVM PlanIsolation = "vm"
)

// Isolations lists the levels, from the lightest.
var Isolations = []PlanIsolation{IsolationSandbox, IsolationContainer, IsolationVM}

// AtLeast reports whether the level keeps an account at least as far
// apart as other does.
func (i PlanIsolation) AtLeast(other PlanIsolation) bool {
	return slices.Index(Isolations, i.orSandbox()) >= slices.Index(Isolations, other.orSandbox())
}

func (i PlanIsolation) orSandbox() PlanIsolation {
	if !slices.Contains(Isolations, i) {
		return IsolationSandbox
	}
	return i
}

// AccountPlan is what a plan gives an account.
type AccountPlan struct {
	// ID is the plan's: a hosting.plan of the server's, or of the account's
	// reseller.
	ID   store.ID `json:"id" doc:"The plan's ID"`
	Name string   `json:"name" doc:"What the plan is called"`
	Code string   `json:"code,omitempty" doc:"The short name billing systems know the plan by"`
	// Limits are by meter: the plan's, with the account's own in their
	// place. A meter left out has no limit, and 0 allows none.
	Limits map[string]int64 `json:"limits,omitempty" doc:"The limits that apply to the account, by meter: the plan's with the account's own in their place; a meter left out has no limit"`
	// Shell is whether the account's people get a shell in its sandbox,
	// over SSH and in the web terminal; without it they get SFTP alone.
	Shell     bool          `json:"shell,omitempty" doc:"Whether the account's people get a shell in its sandbox, over SSH and in the web terminal"`
	Isolation PlanIsolation `json:"isolation" enum:"sandbox,container,vm" doc:"How strongly the account is kept apart from others: sandboxed services, containers, or a system container or VM"`
	// DedicatedIP is whether the account has an IPv4 address of its own,
	// which network.addresses assigns.
	DedicatedIP bool `json:"dedicatedIp,omitempty" doc:"Whether the account gets an IPv4 address of its own"`
	// Features are what the plan turns on, by name, such as FeatureCron.
	Features []string    `json:"features,omitempty" doc:"What the plan turns on, by name"`
	Backups  PlanBackups `json:"backups" doc:"How the account is backed up"`
}

// Has reports whether the plan turns a feature on.
func (p AccountPlan) Has(feature string) bool { return slices.Contains(p.Features, feature) }

// NotInPlan is the error a module refuses something with that needs a
// feature the plan doesn't turn on, or shell access (PlanShell) on a plan
// without it.
func (p AccountPlan) NotInPlan(feature string) *i18n.Error {
	return ErrNotInPlan.New("plan", p.Name, "feature", FeatureKey(feature))
}

// Backup frequencies.
const (
	BackupNone   = "none"
	BackupHourly = "hourly"
	BackupDaily  = "daily"
	BackupWeekly = "weekly"
)

// PlanKind is the kind of hosting plans, by which other modules' specs
// name a plan, as a backup policy that takes the accounts on some plans
// does.
const PlanKind = "hosting.plan"

// PlanBackups is a plan's backup policy, which the backups module follows
// for the accounts on it. Where backups go is the backups module's: the
// policies that take the accounts name their destinations, and a policy
// can take the accounts on some plans, so each plan's backups go where its
// policy sends them.
type PlanBackups struct {
	// Frequency is none, hourly, daily or weekly.
	Frequency   string `json:"frequency" enum:"none,hourly,daily,weekly" doc:"How often the account is backed up"`
	KeepHourly  int    `json:"keepHourly,omitempty" doc:"How many hourly backups are kept"`
	KeepDaily   int    `json:"keepDaily,omitempty" doc:"How many daily backups are kept"`
	KeepWeekly  int    `json:"keepWeekly,omitempty" doc:"How many weekly backups are kept"`
	KeepMonthly int    `json:"keepMonthly,omitempty" doc:"How many monthly backups are kept"`
}

// Features plans turn on, by the name plans list them by. Each is read by
// the module that offers what it turns on.
const (
	// FeatureAlwaysOn lets sites stay running when nobody visits (web).
	FeatureAlwaysOn = "always-on"
	// FeatureGitDeploy lets sites deploy from Git, and preview branches
	// (web).
	FeatureGitDeploy = "git-deploy"
	// FeatureStaging lets sites have staging copies (web).
	FeatureStaging = "staging"
	// FeatureCron lets sites run commands on a schedule (web).
	FeatureCron = "cron"
	// FeatureCustomRuntimes lets sites run on custom builds of their
	// runtime from the builder (web).
	FeatureCustomRuntimes = "custom-runtimes"
	// FeatureContainers lets the account run container images: sites of
	// the container stack (web) and apps (containers).
	FeatureContainers = "containers"
	// FeatureWAF lets sites turn on the web application firewall (web).
	FeatureWAF = "waf"
	// FeaturePageCache lets sites turn on the page cache (web).
	FeaturePageCache = "page-cache"
	// FeatureObjectCache lets sites have an object cache (performance).
	FeatureObjectCache = "object-cache"
	// FeatureSSHKeys lets the account's people sign in over SSH and SFTP
	// with SSH keys (files).
	FeatureSSHKeys = "ssh-keys"
	// FeatureAssistant lets the account's people use the assistant (ai),
	// within the plan's ai.tokens limit.
	FeatureAssistant = "assistant"
	// FeatureAnalytics gives the account's sites visitor analytics
	// (monitoring).
	FeatureAnalytics = "analytics"
)

// PlanFeatures lists the features modules read, in the order plan screens
// show them.
var PlanFeatures = []string{
	FeatureAlwaysOn, FeatureGitDeploy, FeatureStaging, FeatureCron, FeatureSSHKeys, FeatureCustomRuntimes,
	FeatureWAF, FeaturePageCache, FeatureObjectCache, FeatureContainers, FeatureAssistant, FeatureAnalytics,
}

// PlanShell names shell access, which a plan gives with Shell rather than
// as a feature, where NotInPlan refuses it.
const PlanShell = "shell"

// FeatureKey is a feature's name as messages choose their words by:
// with underscores for hyphens.
func FeatureKey(feature string) string { return strings.ReplaceAll(feature, "-", "_") }

// ErrNotInPlan is what a module answers when something needs a feature
// the account's plan doesn't turn on.
var ErrNotInPlan = i18n.Define("capabilities.not_in_plan", http.StatusUnprocessableEntity,
	"The account's plan, {plan}, doesn't include {feature, select, always_on {sites that stay on when nobody visits} git_deploy {deploys from Git} "+
		"staging {staging copies} cron {scheduled jobs} custom_runtimes {custom builds of runtimes} containers {container images} "+
		"waf {the web application firewall} page_cache {the page cache} object_cache {the object cache} ssh_keys {SSH keys} "+
		"assistant {the assistant} analytics {visitor analytics} backups {backups} hourly_backups {hourly backups} daily_backups {daily backups} "+
		"backup_retention {keeping that many backups} shell {shell access} other {{feature}}}. Choose a plan that does, or leave it off.")
