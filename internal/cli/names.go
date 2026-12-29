package cli

import (
	"strings"
	"unicode"

	"github.com/vilanobeachflorida/racksail/internal/api"
)

// coreCommands names the commands of the core's operations that aren't
// those of a kind, including the ones that act on a kind beside its own
// operations, such as installing from a catalog. Operations on kinds are
// named after the kind and the operation, such as "account list" or "web
// site create"; operations a module adds otherwise are named after the
// module and the operation's ID.
var coreCommands = map[string]string{
	"listChangeSets":  "changeset list",
	"getChangeSet":    "changeset get",
	"submitChangeSet": "changeset submit",
	"applyChangeSet":  "changeset apply",
	"undoChangeSet":   "changeset undo",

	"listJobs":   "job list",
	"getJob":     "job get",
	"getJobLogs": "job logs",
	"streamJob":  "job watch",
	"cancelJob":  "job cancel",
	"retryJob":   "job retry",

	"listEvents":     "event list",
	"listEventTypes": "event types",
	"streamEvents":   "event watch",
	"listAudit":      "audit list",
	"exportAudit":    "audit export",

	"getHealth":       "health",
	"getVersion":      "server-version",
	"getMetrics":      "metrics",
	"listOperations":  "operation list",
	"listKinds":       "kind list",
	"getKind":         "kind get",
	"getResource":     "resource get",
	"streamResources": "resource watch",
	"searchResources": "resource search",
	"searchDocs":      "docs search",

	// The kinds add-ons add, which the API serves at paths naming them.
	"listSchemaKindResources":      "kind resources",
	"getSchemaKindResource":        "kind resource",
	"createSchemaKindResource":     "kind create",
	"updateSchemaKindResource":     "kind update",
	"deleteSchemaKindResource":     "kind delete",
	"getSchemaKindResourceHistory": "kind history",
	"runSchemaKindAction":          "kind action",

	"listInbox":        "inbox list",
	"streamInbox":      "inbox watch",
	"dismissInboxItem": "inbox dismiss",
	"restoreInboxItem": "inbox restore",

	"resetUser":        "user reset",
	"setUserPassword":  "user password",
	"issueSignInLink":  "user link",
	"listUserSessions": "user sessions",
	"listUserSSHKeys":  "user ssh-keys",
	"listUserTokens":   "user tokens",
	"revokeUserToken":  "user revoke-token",
	"listRoles":        "role list",

	"getMe":          "me show",
	"listMySessions": "me sessions",
	"listMyDevices":  "me devices",
	"listMyTokens":   "me tokens",
	"revokeMyToken":  "me revoke-token",
	"listMySSHKeys":  "me ssh-keys",
	"listMyPasskeys": "me passkeys",
	"listMyLinks":    "me links",
	"listMyMfa":      "me mfa",
	"getMyAlerts":    "me alerts",

	"openCoreAccount": "account open",

	// racksail theme works on theme files, so the themes the panel applies
	// have a group of their own.
	"listCoreThemes":       "panel-theme list",
	"getCoreTheme":         "panel-theme get",
	"createCoreTheme":      "panel-theme create",
	"updateCoreTheme":      "panel-theme update",
	"deleteCoreTheme":      "panel-theme delete",
	"getCoreThemeHistory":  "panel-theme history",
	"uploadThemePackage":   "panel-theme upload",
	"makeThemeCatalogItem": "panel-theme catalog-item",

	"listHooks":          "hook list",
	"listHookPoints":     "hook points",
	"enableHook":         "hook enable",
	"testRule":           "policy test",
	"listAddonEntries":   "addon entries",
	"streamAddonEntries": "addon watch-entries",
	"getSafeMode":        "addon safe-mode",
	"enterSafeMode":      "addon safe-mode-on",
	"leaveSafeMode":      "addon safe-mode-off",

	"exportModule":       "module export",
	"listModuleSoftware": "module software",
	"listProfiles":       "module profiles",
	"applyProfile":       "module apply-profile",

	"listCatalogItems":      "catalog items",
	"getCatalogItem":        "catalog item",
	"getCatalogItemIcon":    "catalog icon",
	"installCatalogItem":    "catalog install",
	"upgradeInstallation":   "installation upgrade",
	"uninstallInstallation": "installation uninstall",

	"listNotifications":          "notification list",
	"getNotification":            "notification get",
	"listChannelTypes":           "notification channel-types",
	"getNotificationPreferences": "notification preferences",
	"setNotificationPreferences": "notification set-preferences",
	"sendTestNotification":       "notification test",

	// racksail edge runs the edge, so its certificates have a group of
	// their own.
	"listEdgeCertificates":   "certificate list",
	"streamEdgeCertificates": "certificate watch",
	"renewEdgeCertificate":   "certificate renew",

	"getCertificateAuthority":      "certificate authority",
	"downloadCertificateAuthority": "certificate download-authority",
	"replaceCertificateAuthority":  "certificate replace-authority",

	"getSetupWizard":  "setup status",
	"saveSetupWizard": "setup save",
	"checkSetup":      "setup check",
}

// inPlaceOf are operations whose commands are those of a kind's own, which
// then get none, since they do what people mean by them: the module
// manager's take a module by its name, turn on the modules it needs with
// it, delete the resources of one removed and list what each needs and
// costs, where core.module's own change the one resource a mod_ ID names.
// So racksail module has one command for each thing it does.
var inPlaceOf = map[string]string{
	"listModules":   "listCoreModules",
	"getModule":     "getCoreModule",
	"turnOnModule":  "turnOnCoreModule",
	"turnOffModule": "turnOffCoreModule",
	"removeModule":  "removeCoreModule",
}

// replacedBy is inPlaceOf the other way round.
var replacedBy = func() map[string]string {
	out := make(map[string]string, len(inPlaceOf))
	for by, id := range inPlaceOf {
		out[id] = by
	}
	return out
}()

// ReplacedBy returns the ID of the operation whose command takes the place
// of the one an operation would have, or "" when it has its own.
func ReplacedBy(id string) string { return replacedBy[id] }

// handWritten are operations commands of this package cover by hand.
var handWritten = map[string]string{
	"getSession": "whoami",
}

// groupTitles are the one-line help of the core's command groups.
var groupTitles = map[string]string{
	"changeset":    "Preview, apply and undo change sets",
	"job":          "Follow, cancel and retry background jobs",
	"event":        "Read and follow the event timeline",
	"audit":        "Read and export the audit log",
	"operation":    "List what the API can do",
	"kind":         "Describe the kinds of resources, and manage those of the kinds add-ons add",
	"resource":     "Get any resource by its ID, and follow changes",
	"user":         "Manage users, their grants and their access",
	"role":         "List roles and the permission matrix",
	"me":           "See your own user and how you sign in",
	"inbox":        "See what needs your attention, and dismiss it",
	"hook":         "List hooks and hook points, and switch hooks back on",
	"notification": "Read the notifications sent, and set your own preferences",
	"panel-theme":  "Set the themes the panel applies, the server's and resellers', upload their packages and make catalog items of themes",
	"docs":         "Search the panel's documentation",
	"certificate":  "List the certificates the edge serves, renew one, and see the server's own certificate authority",
}

// CommandPath is the words of the command for an operation, after
// racksail: "account list", "web site create" or "job watch".
func CommandPath(op *Operation) []string {
	if name, ok := coreCommands[op.ID]; ok {
		return strings.Fields(name)
	}
	if namedForKind(op) {
		module, name, _ := strings.Cut(op.Kind, ".")
		words := []string{kebab(name)}
		if module != "core" {
			words = append([]string{module}, words...)
		}
		return append(words, kebab(op.Operation))
	}
	if name, ok := handWritten[op.ID]; ok {
		return strings.Fields(name)
	}
	rest := strings.TrimPrefix(op.Path, api.Prefix+"/")
	first, _, _ := strings.Cut(rest, "/")
	return []string{kebab(first), kebab(op.ID)}
}

// namedForKind reports whether an operation's command is named after its
// kind and operation, as every operation of a kind is unless coreCommands
// names it.
func namedForKind(op *Operation) bool {
	return op.Kind != "" && op.Operation != "" && coreCommands[op.ID] == ""
}

// kebab turns camelCase and snake_case names into kebab-case:
// memoryMax becomes memory-max, signin_policy signin-policy and
// listMySSHKeys list-my-ssh-keys.
func kebab(s string) string {
	var b strings.Builder
	runes := []rune(s)
	for i, r := range runes {
		switch {
		case r == '_' || r == ' ' || r == '.':
			b.WriteByte('-')
		case unicode.IsUpper(r):
			prevLower := i > 0 && (unicode.IsLower(runes[i-1]) || unicode.IsDigit(runes[i-1]))
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			prevUpper := i > 0 && unicode.IsUpper(runes[i-1])
			if i > 0 && (prevLower || (prevUpper && nextLower)) {
				b.WriteByte('-')
			}
			b.WriteRune(unicode.ToLower(r))
		default:
			b.WriteRune(r)
		}
	}
	return strings.Trim(strings.ReplaceAll(b.String(), "--", "-"), "-")
}

// pluralTitle makes the plural of a kind's title for help text: Account
// becomes Accounts, Sign-in policy Sign-in policies and Mailbox Mailboxes.
func pluralTitle(title string) string {
	lower := strings.ToLower(title)
	switch {
	case strings.HasSuffix(lower, "y") && len(lower) > 1 && !strings.ContainsRune("aeiou", rune(lower[len(lower)-2])):
		return title[:len(title)-1] + "ies"
	case strings.HasSuffix(lower, "s"), strings.HasSuffix(lower, "x"), strings.HasSuffix(lower, "z"),
		strings.HasSuffix(lower, "ch"), strings.HasSuffix(lower, "sh"):
		return title + "es"
	}
	return title + "s"
}

// lowerFirst lowercases the first letter of a title for the middle of a
// sentence, leaving abbreviations such as DNS alone.
func lowerFirst(s string) string {
	r := []rune(s)
	if len(r) == 0 || (len(r) > 1 && unicode.IsUpper(r[1])) {
		return s
	}
	r[0] = unicode.ToLower(r[0])
	return string(r)
}
