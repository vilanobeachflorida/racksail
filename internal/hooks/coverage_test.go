package hooks_test

import (
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/all"

	// The core's operations beside what they serve are checked too, every
	// package the binary adds them from (TestEveryExtensionIsChecked).
	_ "github.com/vilanobeachflorida/racksail/internal/edge/publishing/publishingapi"
	_ "github.com/vilanobeachflorida/racksail/internal/hooks/hooksapi"
	_ "github.com/vilanobeachflorida/racksail/internal/installer/setupapi"
	_ "github.com/vilanobeachflorida/racksail/internal/modules/modulesapi"
	_ "github.com/vilanobeachflorida/racksail/internal/notify/notifyapi"
	_ "github.com/vilanobeachflorida/racksail/internal/recipes/recipesapi"
	_ "github.com/vilanobeachflorida/racksail/internal/stick/stickapi"
)

// outsidePipeline are the mutating operations that change nothing a hook
// point is about: they control the pipeline itself, or keep what isn't a
// resource. Every other operation that changes something either is an
// operation of a kind, whose hook points exist, or takes dryRun and goes
// through the change pipeline, whose changes reach their hook points.
var outsidePipeline = map[string]string{
	"applyChangeSet":       "applies a preview by planning its request again, which runs the hooks of every change",
	"cancelJob":            "stops a job; what the job was doing ends where it stopped",
	"retryJob":             "carries on a job that failed, whose changes went through their hooks when they were planned",
	"enableHook":           "switches a hook back on in the hook pipeline itself; the audit log records it",
	"enterSafeMode":        "takes add-ons out of the hook pipeline, which can't wait for their hooks; the audit log records it",
	"leaveSafeMode":        "lets add-ons back into the hook pipeline; the audit log records it",
	"sendTestNotification": "sends the signed-in person a message and changes nothing",
	"dismissInboxItem":     "hides an item from the signed-in person's own inbox; nothing Racksail manages changes",
	"restoreInboxItem":     "shows a dismissed item in the signed-in person's own inbox again; nothing Racksail manages changes",
	"uploadThemePackage":   "keeps the files of a theme's package; the theme changes when its core.theme resource does, through the pipeline",
	"startVmsUpload":       "keeps the pieces of an ISO image as they arrive; the image joins the library when its vms.iso resource is created, through the pipeline",
	"putVmsUploadChunk":    "keeps one piece of an upload; the image joins the library when its vms.iso resource is created, through the pipeline",
	"cancelVmsUpload":      "removes the pieces of an upload nobody finished; nothing Racksail manages changes",
	"keepVmsUpload":        "puts an upload for import together in its owner's imports directory; a machine is made from the file when its vms.machine resource is created, through the pipeline",
	"openMailWebmail":      "signs the caller in to a mailbox's webmail with a token that expires; nothing Racksail manages changes, and the audit log records it",
	"setUSBStickLogin":     "sets the login that administers a server running from a USB stick, with its password, a credential, as the installer does; the audit log records it",
	"uploadUSBStickCopy":   "keeps an encrypted copy of a panel's settings until it is restored; nothing Racksail manages changes",
	"restoreUSBStickCopy":  "puts another panel's whole state in the place of this one's, as restoring a server does, with the key that opens it, a credential; the panel restarts",
	"enrollStorageZFSKey":  "asks the firmware to enroll the key ZFS's module is signed with, at the next start, with a one-time password, a credential; the audit log records it",
	"renewEdgeCertificate": "has the edge renew a certificate it obtains and renews on its own anyway, ahead of its schedule; nothing Racksail manages changes, and the audit log records it",
	"saveSetupWizard":      "marks the setup wizard's steps, which only say how far the wizard got; each step's settings go through the pipeline, and the audit log records each save",

	"replaceCertificateAuthority": "makes the authority that signs the server's own certificates anew, as the panel does by itself until a device has its file; no resource changes, and the audit log records it",

	// The web module: a site's files arrive before the deploy that uses
	// them, and a Git host's push asks for changes the webhook submits.
	"uploadWebSiteArchive":  "keeps an archive of a site's files; the site changes when its deploy action does, through the pipeline",
	"receiveWebSiteWebhook": "submits the deploy or the preview a push asks for through the change pipeline, whose changes reach their hook points",

	// A workflow's webhook starts a run, which reaches automations.run.before
	// first; every change the run makes goes through the change pipeline.
	"receiveAutomationsWebhook": "starts a run, which reaches automations.run.before, and whose changes go through the change pipeline",

	"openDatabasesDatabaseInAdminer": "gives a one-time link that signs the caller in to Adminer as a database user; the audit log records it",

	// The assistant keeps people's conversations in its own tables. What
	// an answer changes, it changes by calling operations as the person,
	// which go through the pipeline and reach their hook points.
	"createAiConversation":  "starts a conversation of the caller's own; nothing Racksail manages changes",
	"updateAiConversation":  "renames one of the caller's conversations or changes what the assistant may do in it",
	"deleteAiConversation":  "deletes one of the caller's conversations; nothing Racksail manages changes",
	"deleteAiConversations": "deletes the caller's conversations; nothing Racksail manages changes",
	"sendAiMessage":         "has the assistant answer, at the ai.turn.before and ai.turn.after hook points",
	"decideAiApproval":      "runs or refuses a call the assistant proposed, an operation that goes through the pipeline as the caller",
	"stopAiConversation":    "stops the answer being written; what it already did stays done",
	"runAiShellCommand":     "runs a command an admin approved through the agent, whose audit trail records it, as the conversation does with what it printed",
	"callAiMcp":             "answers an MCP client, whose tool calls are operations that go through the pipeline as the caller",
	"openAiTerminal":        "gives the caller a one-time ticket to their own assistant terminal, whose session the audit log records and whose tool calls are operations that go through the pipeline as the caller",

	// The home module: the mesh network's pre-auth keys and devices are
	// Headscale's own, kept in its database rather than as resources; the
	// audit log records every change of them, and events follow them.
	"createHomeMeshUserKey": "makes a pre-auth key in Headscale, a credential shown once",
	"expireHomeMeshUserKey": "makes a pre-auth key in Headscale stop working, a credential",
	"removeHomeMeshNode":    "removes a device from Headscale, which it joins again with a new key",
	"approveHomeMeshRoutes": "approves the networks a device of Headscale's routes for the others",

	// The files module: an account's files are data rather than settings,
	// changed as the account's own user, as its SFTP users and shell change
	// them, and the audit log records every change.
	"saveFilesContent":       "saves a file of an account as its own user; the audit log records it",
	"createFilesFolder":      "makes a folder in an account's files as its own user; the audit log records it",
	"moveFiles":              "moves an account's files as its own user; the audit log records it",
	"renameFilesEntry":       "renames a file of an account as its own user; the audit log records it",
	"copyFiles":              "copies an account's files as its own user; the audit log records it",
	"changeFilesPermissions": "changes the permissions of an account's files as its own user; the audit log records it",
	"compressFiles":          "makes an archive of an account's files as its own user; the audit log records it",
	"extractFiles":           "unpacks an archive into an account's files as its own user; the audit log records it",
	"trashFiles":             "moves an account's files to its trash, where they can be restored; the audit log records it",
	"restoreFilesTrash":      "puts back what an account's trash holds; the audit log records it",
	"deleteFilesTrashItem":   "deletes what an account's trash holds for good; the audit log records it",
	"emptyFilesTrash":        "empties an account's trash; the audit log records it",
	"startFilesUpload":       "keeps the pieces of a file as they arrive; the account's files change when it is finished",
	"putFilesUploadPiece":    "keeps one piece of an upload; the account's files change when it is finished",
	"cancelFilesUpload":      "removes the pieces of an upload nobody finished; nothing Racksail manages changes",
	"finishFilesUpload":      "puts an uploaded file in an account's files as its own user; the audit log records it",
	"openFilesTerminal":      "gives the caller a one-time ticket to a shell of an account, whose session the terminal log and the audit log record",
	"openFilesRootTerminal":  "gives the caller a one-time ticket to the server's sign-in prompt, whose session the terminal log and the audit log record",

	// How people sign in is kept apart from their users, in the identity
	// service's own tables, and never goes through change sets; the audit
	// log records every change of it.
	"signIn":                    "starts a session, which login policies at auth.login.validate can refuse",
	"signInSecondStep":          "finishes signing in with a second step, which login policies can refuse",
	"finishPasskeySignIn":       "starts a session with a passkey, which login policies can refuse",
	"useSignInLink":             "sets the password of the link's user and signs them in, which login policies can refuse",
	"signOut":                   "ends the caller's own session",
	"setUpFirstAdmin":           "adds the first admin through the change pipeline as the panel itself, which runs the user's hooks, after keeping the password",
	"stepUp":                    "confirms it's the caller for the minutes the sign-in policy says, which their session remembers",
	"beginStepUpMfa":            "starts a second step an add-on provides to confirm it's the caller, which stepUp finishes",
	"startStepUpRedirect":       "starts confirming it's the caller at their outside provider, whose return confirms their session as stepUp does",
	"stopImpersonating":         "ends viewing the panel as someone else, back to the caller's own session",
	"saveSessionPreferences":    "keeps the caller's preferences for the web UI, which aren't part of their user's settings",
	"changeMyPassword":          "changes the caller's password, a credential",
	"beginTotp":                 "starts setting up the caller's authenticator app, a credential",
	"confirmTotp":               "finishes setting up the caller's authenticator app, a credential",
	"removeTotp":                "removes the caller's authenticator app, a credential",
	"newRecoveryCodes":          "replaces the caller's recovery codes, credentials",
	"beginPasskeyRegistration":  "starts adding a passkey of the caller's, a credential",
	"finishPasskeyRegistration": "adds a passkey of the caller's, a credential",
	"renamePasskey":             "renames a passkey of the caller's",
	"removePasskey":             "removes a passkey of the caller's, a credential",
	"beginMfa":                  "starts setting up a second step an add-on provides, a credential",
	"finishMfa":                 "finishes setting up a second step an add-on provides, a credential",
	"disableMfa":                "removes a second step an add-on provides, a credential",
	"endMySession":              "ends one of the caller's own sessions",
	"endMyOtherSessions":        "ends the caller's other sessions",
	"forgetMyDevice":            "forgets a browser the caller trusted",
	"forgetMyDevices":           "forgets every browser the caller trusted",
	"createMyToken":             "makes an API token for the caller, a credential",
	"revokeMyToken":             "revokes one of the caller's API tokens",
	"startLinkingMyIdentity":    "starts linking the caller to an outside identity",
	"linkMyIdentity":            "links the caller to their account at an outside provider, which they can then sign in with",
	"unlinkMyIdentity":          "unlinks an outside identity from the caller",
	"setMyAlerts":               "says where the caller's security alerts go, kept with their credentials",
	"testMyAlerts":              "sends the caller a test alert and changes nothing",
	"setUserPassword":           "sets someone's password, or asks them to choose one: their credentials, not their user's settings",
	"resetUser":                 "helps someone back in as the admin chooses: a sign-in link, or their second steps, sessions, tokens or lockout taken away",
	"issueSignInLink":           "gives someone a one-time link to sign in with",
	"revokeUserToken":           "revokes someone's API token",
	"impersonateUser":           "starts a session viewing the panel as someone, which the audit log records with both people",

	"beginBackupsKeyCeremony": "shows a new backup key once and keeps nothing; typing it back keeps it through the change pipeline",

	"putMigrationUploadChunk": "keeps one piece of the archive a migration reads from in its staging directory; nothing is read from it until the migration's scan action, through the pipeline",
}

// Every operation of every kind has its hook points, at every stage, and
// every API operation that changes something reaches them. A kind, action
// or operation added without them fails here.
func TestEveryOperationHasHookPoints(t *testing.T) {
	reg := hooks.NewRegistry()
	if err := modules.DeclareHookPoints(reg, modules.Default(), store.Kinds()); err != nil {
		t.Fatal(err)
	}
	stages := []changeset.Stage{changeset.StageValidate, changeset.StagePlan, changeset.StageApplied}
	kindOps := map[string][]string{}
	for _, k := range store.Kinds().All() {
		info := k.Info()
		ops := []string{"create", "update", "delete"}
		for _, a := range info.Actions {
			ops = append(ops, a.Name)
		}
		kindOps[info.Name] = ops
		for _, op := range ops {
			for _, st := range stages {
				if p := hooks.KindPoint(info.Name, op, st); !reg.Known(p) {
					t.Errorf("%s has no hook point %s", info.Name, p)
				}
			}
		}
	}
	for _, id := range all.IDs {
		for _, p := range hooks.ModulePoints(id) {
			if !reg.Known(p) {
				t.Errorf("module %s has no hook point %s", id, p)
			}
		}
	}
	for p := range hooks.StaticPoints {
		if !reg.Known(p) {
			t.Errorf("%s isn't declared", p)
		}
	}

	srv := api.New(api.Options{Modules: modules.Default(), Services: &modules.Services{}, Documented: true})
	checked := 0
	for _, op := range srv.Catalog() {
		if !op.Mutating || op.Risk == store.RiskRead || op.Stream {
			continue
		}
		checked++
		switch ops, isKind := kindOps[op.Kind]; {
		case isKind && slices.Contains(ops, op.Operation):
			for _, st := range stages {
				if p := hooks.KindPoint(op.Kind, op.Operation, st); !reg.Known(p) {
					t.Errorf("%s %s (%s) has no hook point %s", op.Method, op.Path, op.ID, p)
				}
			}
		case op.DryRun:
			// It sends its changes through the change pipeline.
		case outsidePipeline[op.ID] != "":
		default:
			t.Errorf("%s %s (%s) changes something without going through the change pipeline or a hook point", op.Method, op.Path, op.ID)
		}
	}
	if checked == 0 {
		t.Error("no operation was checked")
	}
	for id := range outsidePipeline {
		if !slices.ContainsFunc(srv.Catalog(), func(op api.Operation) bool { return op.ID == id }) {
			t.Errorf("%s is allowed outside the pipeline but doesn't exist any more", id)
		}
	}
}

// The operations the binary adds beside what they serve are only checked
// above if this test imports their packages, so it imports every package
// the binary imports for them.
func TestEveryExtensionIsChecked(t *testing.T) {
	fset := token.NewFileSet()
	imports := func(file string) []string {
		t.Helper()
		f, err := parser.ParseFile(fset, file, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, path)
		}
		return out
	}
	binary := imports("../../cmd/racksail/operations.go")
	if len(binary) == 0 {
		t.Fatal("the binary imports no operations")
	}
	checked := imports("coverage_test.go")
	for _, path := range binary {
		if !slices.Contains(checked, path) {
			t.Errorf("the binary adds the operations of %s, which this test doesn't import", path)
		}
	}
}
