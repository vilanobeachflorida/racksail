package main

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
)

// Why some calls that change something take neither dryRun nor an
// Idempotency-Key, as conventions.md allows.
const (
	ceremony   = "a step of signing in or of confirming it's you, which answers the step before and can't be repeated"
	enrollment = "a step of setting up a way to sign in, or changing your own password, which checks what only the first try has"
	secretOnce = "its answer shows a secret once, which a retry mustn't show again"
	noChange   = "it changes nothing"
	delivery   = "a delivery from a repository's host, signed with the site's secret rather than sent with the panel's parameters; a redelivery deploys the same push again"
	protocol   = "a message of a protocol outside programs speak, which says in itself what it asks; the calls it makes take dryRun and Idempotency-Key themselves"
	signedHook = "a delivery to a workflow's signed webhook address rather than a call with the panel's parameters; each delivery starts a run, as its sender asks"
)

var keyless = map[string]string{
	"lookUpSignInLink":       ceremony,
	"useSignInLink":          ceremony,
	"beginPasskeySignIn":     ceremony,
	"finishPasskeySignIn":    ceremony,
	"setUpFirstAdmin":        ceremony,
	"signIn":                 ceremony,
	"signInSecondStep":       ceremony,
	"beginSecondStepMfa":     ceremony,
	"beginSecondStepPasskey": ceremony,
	"signOut":                ceremony,
	"stepUp":                 ceremony,
	"beginStepUpPasskey":     ceremony,
	"beginStepUpMfa":         ceremony,
	"startStepUpRedirect":    ceremony,
	"impersonateUser":        ceremony,
	"stopImpersonating":      ceremony,

	"beginMfa":                  enrollment,
	"finishMfa":                 enrollment,
	"beginTotp":                 enrollment,
	"confirmTotp":               enrollment,
	"beginPasskeyRegistration":  enrollment,
	"finishPasskeyRegistration": enrollment,
	"startLinkingMyIdentity":    enrollment,
	"linkMyIdentity":            enrollment,
	"changeMyPassword":          enrollment,

	"createMyToken":    secretOnce,
	"newRecoveryCodes": secretOnce,
	"issueSignInLink":  secretOnce,
	"resetUser":        secretOnce,
	"openMailWebmail":  secretOnce,

	"addClusterServer":        secretOnce,
	"newClusterServerToken":   secretOnce,
	"addHomeVpnPeer":          secretOnce,
	"rekeyHomeVpnPeer":        secretOnce,
	"createHomeMeshUserKey":   secretOnce,
	"beginBackupsKeyCeremony": secretOnce,
	"openFilesTerminal":       secretOnce,
	"openFilesRootTerminal":   secretOnce,
	"openAiTerminal":          secretOnce,

	"testRule":                       noChange,
	"makeThemeCatalogItem":           noChange,
	"parseContainersCompose":         noChange,
	"importContainersUnraidTemplate": noChange,
	"previewHostingEmail":            noChange,

	"lintDnsZone":           noChange,
	"previewDnsImport":      noChange,
	"receiveWebSiteWebhook": delivery,

	"callAiMcp": protocol,

	"receiveAutomationsWebhook":     signedHook,
	"makeAutomationsWebhookAddress": secretOnce,

	"checkSetup": noChange,
}

// Every call that changes something takes dryRun, which checks it without
// making it, and an Idempotency-Key, whose retries answer as the first
// did, unless keyless says why it can't.
func TestEveryChangeTakesDryRunAndAKey(t *testing.T) {
	out, err := run(t, "openapi")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
			Parameters  []struct {
				In   string `json:"in"`
				Name string `json:"name"`
			} `json:"parameters"`
		} `json:"paths"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	var missing []string
	for path, methods := range doc.Paths {
		for method, op := range methods {
			if method != "post" && method != "put" && method != "patch" && method != "delete" {
				continue
			}
			seen[op.OperationID] = true
			var dry, key bool
			for _, p := range op.Parameters {
				dry = dry || (p.In == "query" && p.Name == "dryRun")
				key = key || (p.In == "header" && p.Name == "Idempotency-Key")
			}
			if _, exempt := keyless[op.OperationID]; dry && key || exempt {
				continue
			}
			missing = append(missing, strings.ToUpper(method)+" "+path+" ("+op.OperationID+")")
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("%d calls change something without dryRun or an Idempotency-Key; give them both, or say in keyless why they can't:\n%s", len(missing), strings.Join(missing, "\n"))
	}
	for id := range keyless {
		if !seen[id] {
			t.Errorf("%s is in keyless but changes nothing the API document has", id)
		}
	}
}
