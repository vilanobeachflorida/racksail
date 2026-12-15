package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// docsPages holds the documentation site's pages.
const docsPages = "../../docs/site/src/content/docs"

var (
	// quotedCommand is a racksail command in a page's text, after sudo
	// or not, and commandLine one on a line of an example, after a $
	// prompt or sudo. A line starting with # is a comment.
	quotedCommand = regexp.MustCompile("`(?:sudo )?(racksail [^`]+)`")
	commandLine   = regexp.MustCompile(`(?m)^\s*(?:\$ )?(?:sudo )?(racksail [^\n]*)$`)
	codeBlock     = regexp.MustCompile("(?ms)^\\s*```[^\\n]*\\n(.*?)^\\s*```")
	// commandWord is what a command's name looks like, where its
	// arguments, options and placeholders don't.
	commandWord = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// unknownCommand says why words don't name commands of root, or nothing
// when each names a command of the one before it until what's left is the
// arguments of one that runs.
func unknownCommand(root *cobra.Command, words []string) string {
	cmd, rest, err := root.Find(words)
	switch {
	case err != nil:
		return err.Error()
	case len(rest) > 0 && (!cmd.Runnable() || cmd.HasAvailableSubCommands()):
		return cmd.CommandPath() + " has no command " + rest[0]
	}
	return ""
}

// TestDocsQuoteCommandsThatExist resolves every racksail command the
// documentation quotes, in its text or its examples, to the binary's own,
// so a renamed or mistyped command shows up here rather than in front of
// someone following the page.
func TestDocsQuoteCommandsThatExist(t *testing.T) {
	root := newRootCommand()
	// A root that couldn't build the commands from the API document says
	// why before anything runs.
	if root.PersistentPreRunE != nil {
		if err := root.PersistentPreRunE(root, nil); err != nil {
			t.Fatal(err)
		}
	}
	// Cobra adds its help and completion commands as the binary runs,
	// before it looks for the command it was given.
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	quoted := 0
	err := filepath.WalkDir(docsPages, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || (filepath.Ext(p) != ".md" && filepath.Ext(p) != ".mdx") {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		var commands []string
		for _, m := range quotedCommand.FindAllStringSubmatch(string(data), -1) {
			commands = append(commands, m[1])
		}
		for _, block := range codeBlock.FindAllStringSubmatch(string(data), -1) {
			for _, m := range commandLine.FindAllStringSubmatch(block[1], -1) {
				commands = append(commands, m[1])
			}
		}
		for _, c := range commands {
			quoted++
			var words []string
			for _, w := range strings.Fields(c)[1:] {
				if !commandWord.MatchString(w) {
					break
				}
				words = append(words, w)
			}
			if problem := unknownCommand(root, words); problem != "" {
				t.Errorf("%s quotes %s, and %s", p, c, problem)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if quoted == 0 {
		t.Fatal("found no racksail commands in the documentation")
	}
}
