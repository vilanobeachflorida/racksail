package architecture

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/installer/setupapi"
)

var (
	selectCase = regexp.MustCompile(`(\w+) \{([^{}]*)\}`)
	pageTitle  = regexp.MustCompile(`(?m)^## (.+)$`)
)

// wizardWords returns the setup wizard's English messages, the titles of
// its steps among them.
func wizardWords(t *testing.T) map[string]string {
	t.Helper()
	var messages map[string]string
	if err := json.Unmarshal([]byte(readDoc(t, "../../ui/src/app/onboarding/messages/wizard/en.json")), &messages); err != nil {
		t.Fatal(err)
	}
	return messages
}

// TestSetupWizardIsDescribedInOrder holds what overview.md and the setup
// wizard's page say of the wizard to its steps, setupapi.StepIDs: the
// overview names each by the title the panel shows it under, in the order
// the wizard takes them, and calls the key what the wizard calls it; the
// page has a section for each, under the same title, in the same order.
func TestSetupWizardIsDescribedInOrder(t *testing.T) {
	words := wizardWords(t)
	cases := map[string]string{}
	for _, m := range selectCase.FindAllStringSubmatch(words["onboarding.stepTitle"], -1) {
		cases[m[1]] = m[2]
	}
	var titles []string
	for _, id := range setupapi.StepIDs {
		title, ok := cases[id]
		if !ok {
			title = cases["other"]
		}
		if title == "" {
			t.Fatalf("onboarding.stepTitle gives the %s step no title", id)
		}
		titles = append(titles, title)
	}

	var line string
	for _, l := range strings.Split(readDoc(t, "overview.md"), "\n") {
		if strings.Contains(l, "runs the setup wizard") {
			line = l
		}
	}
	if line == "" {
		t.Fatal("overview.md no longer says what the setup wizard asks")
	}
	rest := line
	for i, title := range titles {
		at := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(title) + `\b`).FindStringIndex(rest)
		if at == nil {
			t.Errorf("overview.md doesn't name the wizard's step %d, %s, after the steps before it, as the wizard takes them (%s):\n%s",
				i+1, title, strings.Join(titles, ", "), line)
			continue
		}
		rest = rest[at[1]:]
	}
	key := strings.TrimPrefix(strings.ToLower(words["onboarding.backupsKey"]), "the ")
	if key == "" || !strings.Contains(line, key) {
		t.Errorf("overview.md doesn't call the key the wizard makes what the wizard calls it, the %s:\n%s", key, line)
	}

	page := sitePages + "getting-started/setup-wizard.md"
	var sections []string
	for _, m := range pageTitle.FindAllStringSubmatch(codeFence.ReplaceAllString(readDoc(t, page), ""), -1) {
		sections = append(sections, m[1])
	}
	if !slices.Equal(sections, titles) {
		t.Errorf("%s has the sections %v, but the wizard's steps are %v, in that order", page, sections, titles)
	}
}
