package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/events/webhook"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/hooks/addons"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// testActors signs a request in as the actor its Authorization header
// names: "Test admin", "Test nobody", or no one without the header.
type testActors map[string]*auth.Actor

func (a testActors) Authenticate(ctx context.Context, r *http.Request) (*auth.Actor, error) {
	name, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Test ")
	if !ok {
		return nil, nil
	}
	actor, ok := a[name]
	if !ok {
		return nil, i18n.ErrUnauthenticated.New()
	}
	return actor.Clone(), nil
}

// sshKey is a public key the table's calls add and find.
const sshKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGFw7LvwMxHf0FpGF5oxM8D5Gd+wMx3sVQyBO9g0R4e7 laptop"

// call is how the test calls one operation: what fills its path, the
// query parameters it needs, and its body, which must be one the operation
// takes, so that its handler runs.
type call struct {
	path  map[string]string
	query url.Values
	body  any
	// open operations need nothing more than a sign-in: they answer with
	// what the caller may see, or about the caller's own things.
	open bool
	// refusals are what an open operation may still answer about the
	// caller's own state or the test's request, such as a ceremony that was
	// never started; none of them is about what the caller may do.
	refusals []string
}

// Every operation the panel serves, the core's, the extension system's,
// the module manager's, the catalog's, notifications' and every module's,
// checks permissions before it reads or does anything for the caller.
// Without signing in nothing protected answers; signed in without any
// grant, every operation answers as the authorizer does, forbidden or not
// found, unless it is one that only needs a sign-in. An operation that
// isn't in the table below, or generated for a kind, fails the test.
func TestEveryPanelOperationIsAuthorized(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := shortTemp(t)
	t.Setenv("XDG_DATA_HOME", dir)
	cfg, err := config.Dev(dir, config.DevAddresses{Panel: "127.0.0.1:0", EdgeHTTP: "127.0.0.1:0", EdgeHTTPS: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	// Every operation is called twice in a row from one address.
	cfg.API.RateLimit, cfg.API.AnonymousRateLimit = 0, 0
	// A kind an add-on adds, which the API serves at paths that name it.
	guard, err := addons.NewKind("site-guard", "Site guard", hooks.AddonKind{
		Name: "guard.rule", Prefix: "grule", Scope: "server", Title: "Guard rule", Plural: "rules", Description: "A rule the site guard enforces.",
		Schema: map[string]any{"type": "object"}, Actions: []hooks.AddonAction{{Name: "purge", Summary: "Purge what the rule caught", Risk: "low"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Kinds().Register(guard); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Kinds().Unregister("guard.rule") })
	d, err := newDevServer(ctx, cfg, dir, false, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer d.close(context.Background())
	// Both are in a session of the panel's, where they confirmed it's them
	// just now, so the operations for people in the panel, and those that
	// ask them to confirm, answer as the authorizer does.
	now := time.Now()
	actors := testActors{
		"admin": {Type: auth.ActorUser, ID: store.NewID(identity.PrefixUser), Name: "admin", Source: auth.SourceUI,
			SessionID: string(store.NewID(identity.PrefixSession)), SteppedUpAt: now, Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}},
		"nobody": {Type: auth.ActorUser, ID: store.NewID(identity.PrefixUser), Name: "nobody", Source: auth.SourceUI,
			SessionID: string(store.NewID(identity.PrefixSession)), SteppedUpAt: now},
	}
	srv, err := d.core.apiServer(actors, false)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// Things that exist, in an account nobody holds a grant on, so an
	// operation that reads before it authorizes gives itself away.
	account := store.AccountScope(store.NewID("acct"))
	installation := store.NewID(recipes.InstallationKind.Info().Prefix)
	spec, _ := json.Marshal(recipes.InstallationSpec{
		Source: recipes.SourceModule, Module: "web", Item: "secret-shop", ItemKind: recipes.KindApp, Name: "Secret Shop", Version: "9.9.9",
		License: "MIT", LicenseClass: recipes.OpenSource, Recipe: "not a recipe",
	})
	if err := d.core.services.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: installation, Kind: recipes.InstallationKind.Name(), Scope: account}, Spec: spec})
	}); err != nil {
		t.Fatal(err)
	}
	catalog := string(store.NewID(recipes.CatalogKind.Info().Prefix))
	user := store.NewID(identity.PrefixUser)
	userSpec, _ := json.Marshal(identity.UserSpec{
		Username: "carol", Name: "Carol", Email: "carol@example.com",
		Grants:  []auth.Grant{{Role: auth.RoleOwner, Scope: account}},
		SSHKeys: []identity.UserSSHKey{{ID: "sshkey_carol", Name: "laptop", PublicKey: sshKey}},
	})
	if err := d.core.services.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: user, Kind: identity.UserKind.Name(), Scope: account}, Spec: userSpec})
	}); err != nil {
		t.Fatal(err)
	}
	someone := map[string]string{"id": string(user)}
	builtin := theme.Default()
	racksailTheme, err := builtin.JSON()
	if err != nil {
		t.Fatal(err)
	}
	provider := map[string]string{"provider": string(store.NewID(identity.ProviderKind.Info().Prefix))}

	ids := map[string]string{"id": string(store.NewID("res"))}
	server := map[string]any{"level": "server"}
	table := map[string]call{
		// The core's own operations.
		"getVersion":      {open: true},
		"listOperations":  {open: true},
		"listKinds":       {open: true},
		"getKind":         {open: true, path: map[string]string{"name": "core.webhook"}},
		"listEventTypes":  {open: true},
		"listChangeSets":  {open: true},
		"listJobs":        {open: true},
		"streamResources": {open: true},
		"searchResources": {open: true, query: url.Values{"q": {string(installation)}}},
		"searchDocs":      {open: true, query: url.Values{"q": {"backups"}}},
		"listAudit":       {},
		"exportAudit":     {},
		"listEvents":      {},
		"streamEvents":    {},
		"getMetrics":      {},
		"getResource":     {path: map[string]string{"id": string(installation)}},
		"getChangeSet":    {path: map[string]string{"id": string(store.NewID(store.PrefixChangeSet))}},
		"applyChangeSet":  {path: map[string]string{"id": string(store.NewID(store.PrefixChangeSet))}},
		"undoChangeSet":   {path: map[string]string{"id": string(store.NewID(store.PrefixChangeSet))}, body: map[string]any{}},
		"submitChangeSet": {body: map[string]any{"changes": []map[string]any{{
			"op": "create", "kind": "core.webhook", "scope": server, "spec": map[string]any{"url": "https://hooks.example.com/", "events": []string{"*"}},
		}}}},
		"listCoreWebhookDeliveries": {path: map[string]string{"id": string(store.NewID("whk"))}},
		"getCoreWebhookDelivery":    {path: map[string]string{"id": string(store.NewID("whk")), "delivery": string(store.NewID(webhook.DeliveryPrefix))}},
		"getJob":                    {path: map[string]string{"id": string(store.NewID(store.PrefixJob))}},
		"getJobLogs":                {path: map[string]string{"id": string(store.NewID(store.PrefixJob))}},
		"streamJob":                 {path: map[string]string{"id": string(store.NewID(store.PrefixJob))}},
		"cancelJob":                 {path: map[string]string{"id": string(store.NewID(store.PrefixJob))}},
		"retryJob":                  {path: map[string]string{"id": string(store.NewID(store.PrefixJob))}, body: map[string]any{}},
		"listRoles":                 {open: true},

		// The storage module's views of the hardware and the ZFS setup.
		"getStorageInventory":    {},
		"getStorageZFS":          {},
		"enrollStorageZFSKey":    {body: map[string]any{"password": "one-time password"}},
		"listStoragePoolFolders": {path: map[string]string{"id": string(store.NewID("pool"))}},

		// What a server that runs from a USB stick asks for.
		"listUSBStickPools":  {},
		"listUSBStickSpares": {},
		"setUSBStickLogin":   {body: map[string]any{"username": "anna", "password": "correct horse battery"}},
		"listUSBStickCopies": {}, "downloadUSBStickCopy": {},
		"uploadUSBStickCopy":  {body: "a copy"},
		"restoreUSBStickCopy": {body: map[string]any{"from": "upload", "key": "0000-0000"}},

		// The kinds add-ons add, which authorize with the kind's own
		// permissions.
		"listSchemaKindResources":      {path: map[string]string{"name": "guard.rule"}},
		"getSchemaKindResource":        {path: map[string]string{"name": "guard.rule", "id": string(store.NewID("grule"))}},
		"getSchemaKindResourceHistory": {path: map[string]string{"name": "guard.rule", "id": string(store.NewID("grule"))}},
		"createSchemaKindResource":     {path: map[string]string{"name": "guard.rule"}, body: map[string]any{"spec": map[string]any{}, "scope": server}},
		"updateSchemaKindResource":     {path: map[string]string{"name": "guard.rule", "id": string(store.NewID("grule"))}, body: map[string]any{"spec": map[string]any{}}},
		"deleteSchemaKindResource":     {path: map[string]string{"name": "guard.rule", "id": string(store.NewID("grule"))}},
		"runSchemaKindAction":          {path: map[string]string{"name": "guard.rule", "id": string(store.NewID("grule")), "action": "purge"}, body: map[string]any{}},

		// People and access: helping someone back in and viewing the panel
		// as them are for who may manage them, and an account with an owner
		// for who may open accounts.
		"listUserSSHKeys":  {path: someone},
		"listUserSessions": {path: someone},
		"listUserTokens":   {path: someone},
		"revokeUserToken":  {path: map[string]string{"id": string(user), "token": string(store.NewID(identity.PrefixToken))}},
		"issueSignInLink":  {path: someone},
		"setUserPassword":  {path: someone, body: map[string]any{"mustChange": true}},
		"resetUser":        {path: someone, body: map[string]any{"endSessions": true}},
		"impersonateUser":  {path: someone},
		"openCoreAccount":  {body: map[string]any{"slug": "acme", "name": "Acme"}},

		// The caller's own session, user and ways of signing in.
		"getSession":                {open: true},
		"saveSessionPreferences":    {open: true, body: map[string]any{"mode": "dark"}},
		"stepUp":                    {open: true, body: map[string]any{"password": "not their password"}},
		"beginStepUpPasskey":        {open: true},
		"beginStepUpMfa":            {open: true, path: map[string]string{"id": string(store.NewID(identity.ProviderKind.Info().Prefix))}},
		"startStepUpRedirect":       {open: true, path: provider},
		"stopImpersonating":         {open: true, refusals: []string{"auth.not_impersonating"}},
		"getMe":                     {open: true},
		"updateMe":                  {open: true, body: map[string]any{"name": "Nobody"}},
		"changeMyPassword":          {open: true, body: map[string]any{"new": "a kettle of tangerines"}},
		"beginTotp":                 {open: true},
		"confirmTotp":               {open: true, body: map[string]any{"code": "123456"}},
		"removeTotp":                {open: true},
		"newRecoveryCodes":          {open: true},
		"listMyPasskeys":            {open: true},
		"beginPasskeyRegistration":  {open: true, refusals: []string{"auth.passkeys_unavailable"}},
		"finishPasskeyRegistration": {open: true, body: map[string]any{"ceremony": "none", "credential": map[string]any{}}, refusals: []string{"auth.challenge_expired"}},
		"renamePasskey":             {open: true, path: map[string]string{"id": string(store.NewID(identity.PrefixPasskey))}, body: map[string]any{"name": "Laptop"}},
		"removePasskey":             {open: true, path: map[string]string{"id": string(store.NewID(identity.PrefixPasskey))}},
		"listMyMfa":                 {open: true},
		"beginMfa":                  {open: true, path: map[string]string{"id": string(store.NewID(identity.ProviderKind.Info().Prefix))}},
		"finishMfa": {open: true, path: map[string]string{"id": string(store.NewID(identity.ProviderKind.Info().Prefix))}, body: map[string]any{"ceremony": "none"},
			refusals: []string{"auth.challenge_expired"}},
		"disableMfa":             {open: true, path: map[string]string{"id": string(store.NewID(identity.ProviderKind.Info().Prefix))}},
		"listMySessions":         {open: true},
		"endMySession":           {open: true, path: map[string]string{"id": string(store.NewID(identity.PrefixSession))}},
		"endMyOtherSessions":     {open: true},
		"listMyDevices":          {open: true},
		"forgetMyDevice":         {open: true, path: map[string]string{"id": string(store.NewID(identity.PrefixDevice))}},
		"forgetMyDevices":        {open: true},
		"listMyTokens":           {open: true},
		"createMyToken":          {open: true, body: map[string]any{"name": "laptop"}},
		"revokeMyToken":          {open: true, path: map[string]string{"id": string(store.NewID(identity.PrefixToken))}},
		"listMySSHKeys":          {open: true},
		"addMySSHKey":            {open: true, body: map[string]any{"name": "laptop", "publicKey": sshKey}},
		"removeMySSHKey":         {open: true, path: map[string]string{"id": "sshkey_carol"}},
		"listMyLinks":            {open: true},
		"linkMyIdentity":         {open: true, path: provider, body: map[string]any{"username": "nobody", "password": "not their password"}},
		"startLinkingMyIdentity": {open: true, path: provider},
		"unlinkMyIdentity":       {open: true, path: provider},
		"getMyAlerts":            {open: true},
		"setMyAlerts":            {open: true, body: map[string]any{}},
		"testMyAlerts":           {open: true},

		// The attention inbox shows what the caller may see, and dismissals
		// are the caller's own.
		"listInbox":        {open: true},
		"streamInbox":      {open: true},
		"dismissInboxItem": {open: true, path: map[string]string{"id": "suggestion:storage"}},
		"restoreInboxItem": {open: true, path: map[string]string{"id": "suggestion:storage"}},

		// Hooks, rules, safe mode and add-ons.
		"listHooks":          {},
		"listHookPoints":     {},
		"enableHook":         {body: map[string]any{"owner": "addon:site-guard", "point": "web.site.create.validate"}},
		"listAddonEntries":   {open: true},
		"streamAddonEntries": {open: true},
		"getSafeMode":        {},
		"enterSafeMode":      {body: map[string]any{"reason": "testing"}},
		"leaveSafeMode":      {},
		"testRule": {body: map[string]any{
			"rule": map[string]any{"name": "Nothing", "type": "validate", "expression": "false"}, "owner": server,
			"operation": "create", "kind": "core.webhook", "scope": server,
		}},

		// A theme's package is uploaded by whoever may change the theme;
		// anyone signed in may lay out a theme as a catalog item.
		"uploadThemePackage": {body: map[string]any{}},
		"makeThemeCatalogItem": {open: true, body: map[string]any{
			"theme": json.RawMessage(racksailTheme), "summary": "Racksail's own colors", "licenseClass": "open-source",
			"maintainers": []map[string]string{{"name": "Racksail", "github": "racksail"}},
		}},

		// The edge's certificates name every site's and service's names,
		// so they are for who holds a grant on the server.
		"listEdgeCertificates":   {},
		"streamEdgeCertificates": {},
		"renewEdgeCertificate":   {path: map[string]string{"subject": "shop.example.com"}},

		// The server's own authority, whose file is for everyone.
		"getCertificateAuthority":     {},
		"replaceCertificateAuthority": {},

		// The module manager.
		"listModules":        {},
		"getModule":          {path: map[string]string{"id": "web"}},
		"listProfiles":       {},
		"applyProfile":       {path: map[string]string{"profile": "minimal"}},
		"turnOnModule":       {path: map[string]string{"id": "web"}},
		"turnOffModule":      {path: map[string]string{"id": "network"}},
		"removeModule":       {path: map[string]string{"id": "web"}, body: map[string]any{"confirm": "web", "keepData": true}},
		"listModuleSoftware": {path: map[string]string{"id": "mail"}},
		"exportModule":       {path: map[string]string{"id": "web"}},

		// The catalog: its items are for everyone signed in; installing,
		// upgrading and uninstalling are for who may change the account.
		"listCatalogItems":      {open: true},
		"getCatalogItem":        {open: true, path: map[string]string{"catalog": catalog, "item": "secret-shop"}},
		"getCatalogItemIcon":    {open: true, path: map[string]string{"catalog": catalog, "item": "secret-shop"}},
		"installCatalogItem":    {body: map[string]any{"catalog": catalog, "item": "secret-shop", "scope": map[string]any{"level": "account", "id": account.ID}}},
		"upgradeInstallation":   {path: map[string]string{"id": string(installation)}, body: map[string]any{}},
		"uninstallInstallation": {path: map[string]string{"id": string(installation)}, body: map[string]any{}},

		// Containers: what an app's or a stack's containers say is for who
		// may read it, a shell in them for who may open one, reading a
		// compose file or a template for who may create from it, and the
		// engines' images and states for who may read the engine.
		"getContainersAppLogs":           {path: ids},
		"streamContainersAppLogs":        {path: ids},
		"getContainersAppStats":          {path: ids},
		"streamContainersAppStats":       {path: ids},
		"getContainersAppUpdates":        {path: ids},
		"execContainersApp":              {path: ids},
		"getContainersStackLogs":         {path: ids},
		"streamContainersStackLogs":      {path: ids},
		"getContainersStackStats":        {path: ids},
		"streamContainersStackStats":     {path: ids},
		"getContainersStackUpdates":      {path: ids},
		"execContainersStack":            {path: ids},
		"parseContainersCompose":         {body: map[string]any{"compose": "services:\n  web:\n    image: nginx:1.27\n", "scope": server}},
		"importContainersUnraidTemplate": {body: map[string]any{"template": "<Container><Repository>nginx</Repository></Container>", "scope": server}},
		"listContainersImages":           {},
		"listContainersRuntimes":         {},

		// Notifications: the log and the channels are the server's; each
		// person's preferences are their own.
		"listNotifications":          {},
		"getNotification":            {path: map[string]string{"id": string(store.NewID("ntf"))}},
		"listChannelTypes":           {},
		"getNotificationPreferences": {open: true},
		"setNotificationPreferences": {open: true, body: map[string]any{"email": false}},
		"sendTestNotification":       {open: true},

		// The setup wizard is the server's admins'.
		"getSetupWizard":  {},
		"saveSetupWizard": {body: map[string]any{"finished": true}},
		"checkSetup":      {body: map[string]any{}},

		// The backups module: restore points are for who may browse those
		// of their scope, the key and the server's restore for its admins,
		// and an account's backups for who may act on the account.
		"getBackupsOverview":        {},
		"listBackupsPoints":         {},
		"getBackupsPoint":           {path: map[string]string{"point": "backup:" + string(store.NewID("bkdest")) + ":0123456789abcdef"}},
		"listBackupsPointFiles":     {path: map[string]string{"point": "backup:" + string(store.NewID("bkdest")) + ":0123456789abcdef"}},
		"listBackupsRuns":           {},
		"getBackupsRun":             {path: map[string]string{"run": string(store.NewID("bkrun"))}},
		"listBackupsTests":          {},
		"getBackupsKeyState":        {},
		"beginBackupsKeyCeremony":   {},
		"confirmBackupsKeyCeremony": {path: map[string]string{"ceremony": string(store.NewID("bkcer"))}, body: map[string]any{"key": "0000-0000"}},
		"backUpBackupsAccount":      {path: map[string]string{"account": string(account.ID)}},
		"restoreBackupsAccount": {path: map[string]string{"account": string(account.ID)},
			body: map[string]any{"point": "backup:" + string(store.NewID("bkdest")) + ":0123456789abcdef"}},
		"downloadBackupsArchive": {path: map[string]string{"id": string(store.NewID("bkarch"))}},
		"importBackupsArchive": {query: url.Values{"owner": {"account:" + string(account.ID)}},
			body: map[string]any{"path": "/srv/racksail/accounts/acme/acme.tar.zst"}},
		"scanBackupsHostKey":   {query: url.Values{"host": {"backup.example.com"}}},
		"listBackupsProviders": {},
		"listBackupsStandbys":  {},
		"listBackupsServerBackups": {body: map[string]any{
			"destination": map[string]any{"name": "offsite", "type": "local"}, "key": "0000-0000",
		}},
		"restoreBackupsServer": {body: map[string]any{
			"source": map[string]any{"destination": map[string]any{"name": "offsite", "type": "local"}, "key": "0000-0000"}, "snapshot": "0123456789abcdef",
		}},

		// DNS: what reads or changes a zone or a record is for who may read
		// or change it; imports and reverse zones are for who may create
		// zones where they go.
		"lintDnsZone":               {path: map[string]string{"id": string(store.NewID("zone"))}, body: map[string]any{}},
		"checkDnsPropagation":       {path: map[string]string{"id": string(store.NewID("zone"))}, query: url.Values{"type": {"A"}}},
		"checkDnsRecordPropagation": {path: map[string]string{"id": string(store.NewID("rec"))}},
		"checkDnsDelegation":        {path: map[string]string{"id": string(store.NewID("zone"))}},
		"exportDnsZone":             {path: map[string]string{"id": string(store.NewID("zone"))}},
		"listDnsZoneChanges":        {path: map[string]string{"id": string(store.NewID("zone"))}},
		"previewDnsImport": {body: map[string]any{
			"scope": map[string]any{"level": "account", "id": account.ID}, "name": "example.com", "source": "file", "file": "@ 3600 IN A 192.0.2.1",
		}},
		"importDnsZone": {body: map[string]any{
			"scope": map[string]any{"level": "account", "id": account.ID}, "name": "example.com",
			"records": []map[string]any{{"name": "@", "type": "A", "value": "192.0.2.1"}},
		}},
		"importDnsRecords": {path: map[string]string{"id": string(store.NewID("zone"))}, body: map[string]any{
			"records": []map[string]any{{"name": "@", "type": "A", "value": "192.0.2.1"}},
		}},
		"createDnsReverseZone": {body: map[string]any{"scope": map[string]any{"level": "account", "id": account.ID}, "block": "203.0.113.0/24"}},

		// The virtual machines module's.
		"getVmsHost":            {},
		"listVmsCatalog":        {query: url.Values{"owner": {"account:" + string(account.ID)}}},
		"inspectVmsImport":      {body: map[string]any{"definition": "<domain><name>a</name></domain>"}},
		"openVmsMachineConsole": {path: ids},
		"listVmsMachineTargets": {path: ids},
		"startVmsUpload":        {body: map[string]any{"name": "tools.iso", "sizeBytes": 10}},
		"getVmsUpload":          {path: map[string]string{"upload": "0123456789abcdef"}},
		"putVmsUploadChunk":     {path: map[string]string{"upload": "0123456789abcdef", "index": "0"}, body: "a piece"},
		"cancelVmsUpload":       {path: map[string]string{"upload": "0123456789abcdef"}},
		"keepVmsUpload":         {path: map[string]string{"upload": "0123456789abcdef"}},
		// The files module: an account's files and shell are for who may use
		// them; the server's sign-in prompt and the terminal log are the
		// server's admins'.
		"listFilesEntries":           {path: map[string]string{"account": string(account.ID)}},
		"getFilesEntry":              {path: map[string]string{"account": string(account.ID)}},
		"readFilesContent":           {path: map[string]string{"account": string(account.ID)}, query: url.Values{"path": {"index.php"}}},
		"searchFiles":                {path: map[string]string{"account": string(account.ID)}, query: url.Values{"name": {"*.php"}}},
		"listFilesVersions":          {path: map[string]string{"account": string(account.ID)}, query: url.Values{"path": {"index.php"}}},
		"diffFilesVersion":           {path: map[string]string{"account": string(account.ID)}, query: url.Values{"path": {"index.php"}}},
		"downloadFilesFile":          {path: map[string]string{"account": string(account.ID)}, query: url.Values{"path": {"index.php"}}},
		"saveFilesContent":           {path: map[string]string{"account": string(account.ID)}, body: map[string]any{"path": "index.php", "content": "<?php"}},
		"createFilesFolder":          {path: map[string]string{"account": string(account.ID)}, body: map[string]any{"path": "new"}},
		"moveFiles":                  {path: map[string]string{"account": string(account.ID)}, body: map[string]any{"paths": []string{"a"}, "to": "b"}},
		"renameFilesEntry":           {path: map[string]string{"account": string(account.ID)}, body: map[string]any{"path": "a", "name": "b"}},
		"copyFiles":                  {path: map[string]string{"account": string(account.ID)}, body: map[string]any{"paths": []string{"a"}, "to": "b"}},
		"changeFilesPermissions":     {path: map[string]string{"account": string(account.ID)}, body: map[string]any{"paths": []string{"a"}, "mode": 420}},
		"compressFiles":              {path: map[string]string{"account": string(account.ID)}, body: map[string]any{"dest": "a.zip"}},
		"extractFiles":               {path: map[string]string{"account": string(account.ID)}, body: map[string]any{"archive": "a.zip", "dest": "a"}},
		"listFilesTrash":             {path: map[string]string{"account": string(account.ID)}},
		"trashFiles":                 {path: map[string]string{"account": string(account.ID)}, body: map[string]any{"paths": []string{"a"}}},
		"restoreFilesTrash":          {path: map[string]string{"account": string(account.ID), "item": "20261026120000-0123abcd"}, body: map[string]any{}},
		"deleteFilesTrashItem":       {path: map[string]string{"account": string(account.ID), "item": "20261026120000-0123abcd"}},
		"emptyFilesTrash":            {path: map[string]string{"account": string(account.ID)}},
		"listFilesUploads":           {path: map[string]string{"account": string(account.ID)}},
		"startFilesUpload":           {path: map[string]string{"account": string(account.ID)}, body: map[string]any{"path": "a.bin", "size": 10}},
		"getFilesUpload":             {path: map[string]string{"account": string(account.ID), "upload": strings.Repeat("a", 32)}},
		"putFilesUploadPiece":        {path: map[string]string{"account": string(account.ID), "upload": strings.Repeat("a", 32), "index": "0"}, body: "a piece"},
		"finishFilesUpload":          {path: map[string]string{"account": string(account.ID), "upload": strings.Repeat("a", 32)}},
		"cancelFilesUpload":          {path: map[string]string{"account": string(account.ID), "upload": strings.Repeat("a", 32)}},
		"listFilesSSHKeys":           {path: map[string]string{"account": string(account.ID)}},
		"openFilesTerminal":          {body: map[string]any{"account": account.ID}},
		"openFilesRootTerminal":      {body: map[string]any{}},
		"connectFilesTerminal":       {path: map[string]string{"ticket": strings.Repeat("a", 48)}},
		"connectFilesRootTerminal":   {path: map[string]string{"ticket": strings.Repeat("a", 48)}},
		"listFilesTerminalSessions":  {},
		"getFilesTerminalTranscript": {path: map[string]string{"session": strings.Repeat("a", 32)}},

		// The migration module: migrations are the server's admins'.
		"listMigrationSources":    {},
		"lookUpMigrationHostKeys": {body: map[string]any{"host": "old.example.com"}},
		"importMigrationAccounts": {path: map[string]string{"id": string(store.NewID("mig"))}, body: map[string]any{}},
		"getMigrationUpload":      {path: map[string]string{"id": string(store.NewID("mig"))}},
		"putMigrationUploadChunk": {path: map[string]string{"id": string(store.NewID("mig")), "index": "0"}, body: "a piece"},
		// The network module: the server's network is its admins'.
		"getNetworkInventory":     {},
		"getNetworkPendingChange": {},
		"confirmNetworkChange":    {body: map[string]any{"token": strings.Repeat("a", 32)}},
		"undoNetworkChange":       {body: map[string]any{"token": strings.Repeat("a", 32)}},
		"listNetworkBans":         {},
		"checkNetworkAddress":     {path: map[string]string{"id": string(store.NewID("netip"))}},
		"checkNetworkMail":        {},

		// The web module: everything about a site is for who may see or
		// change it; the runtime versions and presets to choose from are
		// the same for everyone.
		"getWebSiteDns":            {path: ids},
		"getWebSiteLogs":           {path: ids},
		"streamWebSiteLogs":        {path: ids},
		"getWebSiteUsage":          {path: ids},
		"streamWebSiteUsage":       {path: ids},
		"getWebAccountUsage":       {query: url.Values{"account": {string(store.NewID("acct"))}}},
		"detectWebSite":            {path: ids},
		"uploadWebSiteArchive":     {path: ids, body: map[string]any{}},
		"makeWebSiteDeployKey":     {path: ids},
		"makeWebSiteWebhookSecret": {path: ids},
		"setWebSiteSecret":         {path: map[string]string{"id": ids["id"], "name": "API_KEY"}, body: map[string]any{"value": "s3cret"}},
		"deleteWebSiteSecret":      {path: map[string]string{"id": ids["id"], "name": "API_KEY"}},
		"setWebSitePassword":       {path: ids, body: map[string]any{"path": "/admin", "username": "ann", "password": "correct horse"}},
		"createWebSiteStaging":     {path: ids, body: map[string]any{}},
		"listWebRuntimeLines":      {open: true},
		"listWebPresets":           {open: true},

		// The hosting module's.
		"listHostingMeters":               {},
		"getHostingAccountUsage":          {path: map[string]string{"account": string(account.ID)}},
		"getHostingOverview":              {},
		"provisionHostingAccount":         {body: map[string]any{"slug": "acme", "name": "Acme", "plan": "starter"}},
		"getHostingProvisionedAccount":    {path: map[string]string{"ref": "acme"}},
		"changeHostingProvisionedAccount": {path: map[string]string{"ref": "acme"}, body: map[string]any{"action": "suspend"}},
		"previewHostingEmail":             {body: map[string]any{"template": "welcome"}},
		"removeHostingReseller":           {path: map[string]string{"id": string(store.NewID("rsl"))}},

		// The marketplace: what catalogs offer is for everyone signed in,
		// with the installations of it the caller may see; installing and
		// upgrading add-ons authorize where they go and what they change.
		"getMarketplaceItem":           {open: true, path: map[string]string{"catalog": catalog, "item": "secret-shop"}},
		"listMarketplaceInstallations": {open: true},
		"getMarketplaceInstallation":   {path: map[string]string{"id": string(installation)}},
		"installMarketplaceAddon": {body: map[string]any{
			"catalog": catalog, "item": "secret-guard", "scope": map[string]any{"level": "account", "id": account.ID}, "approved": map[string]any{},
		}},
		"upgradeMarketplaceAddon": {path: map[string]string{"id": string(store.NewID("acaddon"))}, body: map[string]any{}},

		// The builder: what can be built, and the build of a recipe hash.
		"listBuilderOffers": {},
		"getBuilderBundle":  {path: map[string]string{"hash": strings.Repeat("a", 64)}},

		// The databases module: the engines are for who may see servers,
		// and the servers new databases can go on for who may make them;
		// the rest act on a server, database or user, whose own
		// permissions decide.
		"getDatabasesEngines":     {},
		"listDatabasesPlacements": {},
		"checkDatabasesServerCompatibility": {path: map[string]string{"id": string(store.NewID("dbserver"))},
			query: url.Values{"engine": {"mysql"}, "version": {"8.4"}}},
		"rotateDatabasesUserPassword":    {path: map[string]string{"id": string(store.NewID("dbuser"))}, body: map[string]any{}},
		"cloneDatabasesDatabase":         {path: map[string]string{"id": string(store.NewID("db"))}, body: map[string]any{"name": "acme_copy"}},
		"openDatabasesDatabaseInAdminer": {path: map[string]string{"id": string(store.NewID("db"))}, body: map[string]any{}},

		// The multi-server module: adding servers and their join tokens
		// are for who may join servers; the ranking and the hub are for who
		// may read the cluster's servers.
		"addClusterServer":      {body: map[string]any{"name": "web2"}},
		"newClusterServerToken": {path: map[string]string{"id": string(store.NewID("srv"))}, body: map[string]any{}},
		"rankClusterServers":    {},
		"getClusterHub":         {},
		"streamCluster":         {},

		// The home extras module: reading a UPS, a peer's configuration or
		// a mesh user's keys, adding a peer and making keys act on that
		// resource, whose permissions decide; the mesh network's devices,
		// the sensors, the public address, the DNS providers and the
		// sign-in provider are for who may read or manage those kinds, and
		// who may use an app is for who may see the app and the users.
		"getHomeUpsReadings":    {path: map[string]string{"id": string(store.NewID("ups"))}},
		"addHomeVpnPeer":        {path: map[string]string{"id": string(store.NewID("vpn"))}, body: map[string]any{"name": "Phone"}},
		"rekeyHomeVpnPeer":      {path: map[string]string{"id": string(store.NewID("vpnpeer"))}},
		"getHomeVpnPeerConfig":  {path: map[string]string{"id": string(store.NewID("vpnpeer"))}},
		"listHomeMeshNodes":     {},
		"removeHomeMeshNode":    {path: map[string]string{"node": "1"}},
		"approveHomeMeshRoutes": {path: map[string]string{"node": "1"}, body: map[string]any{"routes": []string{"192.168.1.0/24"}}},
		"listHomeMeshUserKeys":  {path: map[string]string{"id": string(store.NewID("meshuser"))}},
		"createHomeMeshUserKey": {path: map[string]string{"id": string(store.NewID("meshuser"))}, body: map[string]any{}},
		"expireHomeMeshUserKey": {path: map[string]string{"id": string(store.NewID("meshuser")), "key": "1"}},
		"readHomeSensors":       {},
		"getHomePublicAddress":  {},
		"listHomeDnsProviders":  {},
		"getHomeAccess":         {query: url.Values{"resource": {string(store.NewID("ssoapp"))}}},
		"getHomeOidcProvider":   {},

		// Performance: the defaults and the presets are for who may see
		// profiles; the rest are about a site or a database server, which
		// its own read permission decides, and suggestions only exist for
		// what the caller may read.
		"getPerformanceDefaults":     {},
		"listPerformanceSuggestions": {},
		"listPerformanceAppPresets":  {},
		"getPerformanceTarget":       {path: map[string]string{"id": string(store.NewID("site"))}},
		"measurePerformanceTarget":   {path: map[string]string{"id": string(store.NewID("site"))}},
		"applyPerformanceSuggestion": {path: map[string]string{"id": "sug_00112233445566778899"}},
		"turnOnPerformancePageCache": {path: map[string]string{"id": string(store.NewID("site"))}},
		"addPerformanceObjectCache":  {path: map[string]string{"id": string(store.NewID("site"))}, body: map[string]any{}},
		"optimizePerformanceImages":  {path: map[string]string{"id": string(store.NewID("site"))}, body: map[string]any{}},

		// Security scanning: findings, the quarantine and runs list what the
		// caller may see; one finding or quarantined file is for who may see
		// its account's; the summary counts for who may read findings
		// somewhere; integrity, the engines and signatures are the server's
		// admins'.
		"listSecurityFindings":       {open: true},
		"getSecuritySummary":         {},
		"setSecurityFindingState":    {path: map[string]string{"id": "f0123456789abcdef01234567"}, body: map[string]any{"state": "ignored"}},
		"quarantineSecurityFinding":  {path: map[string]string{"id": "f0123456789abcdef01234567"}},
		"listSecurityQuarantine":     {open: true},
		"restoreSecurityQuarantined": {path: map[string]string{"id": "q0123456789abcdef01234567"}, body: map[string]any{}},
		"deleteSecurityQuarantined":  {path: map[string]string{"id": "q0123456789abcdef01234567"}},
		"listSecurityRuns":           {open: true},
		"getSecurityIntegrityReport": {},
		"getSecurityEngines":         {},
		"updateSecuritySignatures":   {},

		// Mail: the queue and the trace are the server's; the rest are a
		// domain's or a mailbox's.
		"listMailQueue":           {},
		"getMailQueueMessage":     {path: map[string]string{"queueId": "4bQxYk2rLzz9vQ"}},
		"traceMail":               {},
		"traceMailDomain":         {path: map[string]string{"id": string(store.NewID("mdom"))}},
		"listMailDmarcReports":    {path: map[string]string{"id": string(store.NewID("mdom"))}},
		"listMailTlsReports":      {path: map[string]string{"id": string(store.NewID("mdom"))}},
		"checkMailDeliverability": {path: map[string]string{"id": string(store.NewID("mdom"))}},
		"fixMailDeliverability":   {path: map[string]string{"id": string(store.NewID("mdom"))}, body: map[string]any{"fix": "dkim_on"}},
		"listMailQuarantine":      {path: map[string]string{"id": string(store.NewID("mbox"))}},
		"getMailQuarantined":      {path: map[string]string{"id": string(store.NewID("mbox")), "queueId": "4bQxYk2rLzz9vQ"}},
		"openMailWebmail":         {path: map[string]string{"id": string(store.NewID("mbox"))}},
		"getMailAppleProfile":     {path: map[string]string{"id": string(store.NewID("mbox"))}},
		"getMailSieve":            {path: map[string]string{"id": string(store.NewID("mbox"))}},
		"getMailClientSetup":      {path: map[string]string{"id": string(store.NewID("mbox"))}},

		// Monitoring: the overview, the series, services and warnings list
		// what the caller may see, and the metrics Racksail records and its
		// pulses are the same for everyone; the server's metrics, logs and
		// security are its admins', dismissing a warning is for who may
		// change monitoring's settings, and a site's analytics, bots and
		// access log are for who may see or change the site.
		"getMonitoringOverview":      {open: true},
		"streamMonitoring":           {open: true},
		"listMonitoringMetrics":      {open: true},
		"listMonitoringSeries":       {open: true},
		"listMonitoringServices":     {open: true},
		"listMonitoringWarnings":     {open: true},
		"dismissMonitoringWarning":   {path: map[string]string{"id": "kernel_error"}},
		"queryMonitoringMetrics":     {query: url.Values{"name": {"system.cpu"}}},
		"readMonitoringLogs":         {},
		"streamMonitoringLogs":       {},
		"listMonitoringAlerts":       {},
		"getMonitoringSecurity":      {},
		"checkMonitoringSecurity":    {},
		"getMonitoringPrometheus":    {},
		"searchMonitoringSiteAccess": {path: ids},
		"getMonitoringSiteReport":    {path: ids},
		"getMonitoringSiteBots":      {path: ids},
		"setMonitoringSiteBots":      {path: ids, body: map[string]any{"rules": map[string]any{"ai": "block"}}},

		// The shares module: the pools new shares can go in are for who may
		// make shares.
		"listSharesPools": {},

		// The assistant: conversations are the caller's own, but talking to
		// it at all is for who may use it where their grants are.
		"getAiStatus":           {},
		"listAiTools":           {},
		"listAiConversations":   {},
		"createAiConversation":  {body: map[string]any{"mode": "ask"}},
		"deleteAiConversations": {},
		"getAiConversation":     {path: map[string]string{"id": string(store.NewID("aiconv"))}},
		"updateAiConversation":  {path: map[string]string{"id": string(store.NewID("aiconv"))}, body: map[string]any{"title": "Mail"}},
		"deleteAiConversation":  {path: map[string]string{"id": string(store.NewID("aiconv"))}},
		"sendAiMessage":         {path: map[string]string{"id": string(store.NewID("aiconv"))}, body: map[string]any{"text": "Why is mail slow?"}},
		"decideAiApproval":      {path: map[string]string{"id": string(store.NewID("aiconv")), "call": "call_1"}, body: map[string]any{"approve": true}},
		"runAiShellCommand":     {path: map[string]string{"id": string(store.NewID("aiconv")), "call": "call_1"}},
		"stopAiConversation":    {path: map[string]string{"id": string(store.NewID("aiconv"))}},
		"streamAiConversation":  {path: map[string]string{"id": string(store.NewID("aiconv"))}},
		"runAiDiagnosis":        {path: map[string]string{"check": "disk"}},
		"searchAiDocs":          {query: url.Values{"q": {"backups"}}},
		"callAiMcp":             {body: map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}},
		"openAiTerminal":        {body: map[string]any{"start": "new"}},
		"connectAiTerminal":     {path: map[string]string{"ticket": strings.Repeat("a", 48)}},
		"getAiModelProgress":    {path: map[string]string{"id": string(store.NewID("aimodel"))}},
		"streamAiModelProgress": {path: map[string]string{"id": string(store.NewID("aimodel"))}},
		"getAiUsage":            {},
		"listAiProviderTypes":   {},

		// Automations: runs, their overview and exports are for who may read
		// the workflow, an import for who may make or change workflows where
		// it goes, a webhook's address for who may change the workflow, and
		// the places new workflows can go for who may make them somewhere.
		"listAutomationsRuns":           {},
		"getAutomationsOverview":        {},
		"getAutomationsRun":             {path: map[string]string{"run": string(store.NewID("aurun"))}},
		"exportAutomationsWorkflow":     {path: map[string]string{"id": string(store.NewID("auwf"))}},
		"importAutomationsWorkflow":     {body: map[string]any{"yaml": "format: 1\nworkflow:\n  name: x\n", "scope": map[string]any{"level": "account", "id": string(account.ID)}}},
		"makeAutomationsWebhookAddress": {path: map[string]string{"id": string(store.NewID("auwf")), "trigger": "hook"}},
		"listAutomationsPlaces":         {},
	}

	do := func(who, method, path string, body any) *http.Response {
		var r io.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			r = bytes.NewReader(raw)
		}
		req := httptest.NewRequest(method, path, r)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if who != "" {
			req.Header.Set("Authorization", "Test "+who)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Result()
	}
	problem := func(resp *http.Response) (string, string) {
		raw, _ := io.ReadAll(resp.Body)
		var p struct {
			Code string `json:"code"`
		}
		json.Unmarshal(raw, &p)
		return p.Code, string(raw)
	}

	seen := map[string]bool{}
	checked := 0
	for _, op := range srv.Catalog() {
		if op.Public {
			continue
		}
		if generatedForKind(op) {
			// Their handlers are the same code for every kind, which the
			// API's own tests call with resources and bodies of their own;
			// here every one is called for each kind: a create where the
			// kind's resources belong, the rest on one that doesn't exist.
			path := strings.ReplaceAll(op.Path, "{id}", ids["id"])
			body := generatedBody(op)
			if resp := do("", op.Method, path, body); resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("%s without signing in = %d", op.ID, resp.StatusCode)
			}
			resp := do("nobody", op.Method, path+"?dryRun=true", body)
			if code, body := problem(resp); code != "core.forbidden" && code != "core.not_found" {
				t.Errorf("%s without a grant = %d %s %s", op.ID, resp.StatusCode, code, body)
			}
			continue
		}
		c, ok := table[op.ID]
		if !ok {
			t.Errorf("%s %s (%s) isn't in the table of how its authorization is checked; add it", op.Method, op.Path, op.ID)
			continue
		}
		seen[op.ID] = true
		checked++
		path := op.Path
		for name, value := range c.path {
			path = strings.ReplaceAll(path, "{"+name+"}", value)
		}
		if strings.Contains(path, "{") {
			t.Errorf("%s: the table doesn't fill in %s", op.ID, path)
			continue
		}
		params := url.Values{}
		for name, values := range c.query {
			params[name] = values
		}
		if op.DryRun {
			params.Set("dryRun", "true")
		}
		query := ""
		if len(params) > 0 {
			query = "?" + params.Encode()
		}
		if resp := do("", op.Method, path+query, c.body); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s without signing in = %d", op.ID, resp.StatusCode)
		}
		if op.Stream && c.open {
			continue
		}
		resp := do("nobody", op.Method, path+query, c.body)
		code, body := problem(resp)
		switch {
		case c.open:
			if resp.StatusCode >= 400 && resp.StatusCode != http.StatusNotFound && !slices.Contains(c.refusals, code) {
				t.Errorf("%s needs only a sign-in, but answered %d %s", op.ID, resp.StatusCode, body)
			}
		case resp.StatusCode < 400:
			t.Errorf("%s succeeded without a grant: %d %s", op.ID, resp.StatusCode, body)
		case code != "core.forbidden" && code != "core.not_found":
			// Anything else means the handler read or did something for
			// the caller before it asked the authorizer.
			t.Errorf("%s answered %d %s without a grant, not as the authorizer would: %s", op.ID, resp.StatusCode, code, body)
		}
	}
	if checked == 0 {
		t.Fatal("no operation was checked")
	}
	for id := range table {
		if !seen[id] {
			t.Errorf("%s is in the table but the panel has no such operation", id)
		}
	}

	// The routes add-ons serve, which the operation catalog doesn't list,
	// answer only those who may use the add-on.
	for _, path := range []string{"/api/v1/addons/site-guard/scans", "/api/v1/addons/site-guard/ui/index.html"} {
		if resp := do("", http.MethodGet, path, nil); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s without signing in = %d", path, resp.StatusCode)
		}
		if resp := do("nobody", http.MethodGet, path, nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s without a grant = %d", path, resp.StatusCode)
		}
	}
	// The frames of add-ons' screens are signed in by their token alone,
	// so one nobody opened answers nobody, whoever asks.
	frame := "/api/v1/addons/site-guard/frames/" + strings.Repeat("a", 43) + "/ui/index.html"
	for _, who := range []string{"", "nobody", "admin"} {
		if resp := do(who, http.MethodGet, frame, nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("a frame nobody opened, for %q = %d", who, resp.StatusCode)
		}
	}

	// The admin reaches what nobody may: the table's calls are real ones.
	if resp := do("admin", http.MethodPost, "/api/v1/catalog/installations/"+string(installation)+"/upgrade?dryRun=true", map[string]any{}); resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden {
		code, body := problem(resp)
		t.Errorf("the admin upgrading the installation = %d %s %s", resp.StatusCode, code, body)
	}
}

// generatedBody is a body a generated operation takes: for a create, an
// empty spec owned where resources of the kind belong, in an account or at
// a reseller nobody holds a grant on; for an update, an empty spec; for an
// action that takes input, empty input.
func generatedBody(op api.Operation) any {
	k, _ := store.Kinds().Get(op.Kind)
	info := k.Info()
	switch op.Operation {
	case "create":
		scope := map[string]any{"level": string(info.Scope)}
		switch info.Scope {
		case store.ScopeAccount:
			scope["id"] = store.NewID("acct")
		case store.ScopeReseller:
			scope["id"] = store.NewID("rsl")
		}
		return map[string]any{"scope": scope, "spec": map[string]any{}}
	case "update":
		return map[string]any{"spec": map[string]any{}}
	}
	if a, ok := info.Action(op.Operation); ok && a.Input != nil {
		return map[string]any{}
	}
	return nil
}

// generatedForKind reports whether the API generated an operation for a
// kind: list, create, get, update, delete and history, and one for each of
// its actions, at the kind's own path.
func generatedForKind(op api.Operation) bool {
	k, ok := store.Kinds().Get(op.Kind)
	if !ok || op.Kind == "" {
		return false
	}
	info := k.Info()
	base := api.KindPath(info)
	switch {
	case op.Path == base:
		return (op.Method == http.MethodGet && op.Operation == "list") || (op.Method == http.MethodPost && op.Operation == "create")
	case op.Path == base+"/{id}":
		return slices.Contains([]string{"get", "update", "delete"}, op.Operation)
	case op.Path == base+"/{id}/history":
		return op.Operation == "history"
	case strings.HasPrefix(op.Path, base+"/{id}/actions/"):
		name := strings.TrimPrefix(op.Path, base+"/{id}/actions/")
		return name == op.Operation && slices.ContainsFunc(info.Actions, func(a store.Action) bool { return a.Name == name })
	}
	return false
}
