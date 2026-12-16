package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Renovate merges a new cosign by itself after the pins workflow added the
// checksums. Two things would keep it from that without a word: it leaves a
// branch alone that someone else pushed to, and GitHub starts no checks for
// what a workflow pushes.
func TestRenovateMergesWhatThePinsWorkflowCompletes(t *testing.T) {
	read := func(name ...string) string {
		data, err := os.ReadFile(filepath.Join(append([]string{"..", "..", ".github"}, name...)...))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	var settings struct {
		Ignored []string `json:"gitIgnoredAuthors"`
	}
	if err := json.Unmarshal([]byte(read("renovate.json")), &settings); err != nil {
		t.Fatal(err)
	}
	pins := read("workflows", "pins.yml")
	emails := regexp.MustCompile(`git config user\.email "(.+)"`).FindAllStringSubmatch(pins, -1)
	if len(emails) == 0 {
		t.Fatal("the pins workflow doesn't say who commits")
	}
	for _, email := range emails {
		if !slices.Contains(settings.Ignored, email[1]) {
			t.Errorf("Renovate leaves a branch alone once %s pushed to it", email[1])
		}
	}
	if !strings.Contains(pins, "gh workflow run ci.yml --ref") {
		t.Error("the pins workflow pushes without starting the checks")
	}
	if !regexp.MustCompile(`(?m)^  workflow_dispatch:`).MatchString(read("workflows", "ci.yml")) {
		t.Error("no workflow can start the checks")
	}
}
