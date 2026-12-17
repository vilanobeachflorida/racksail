// Command updates brings new versions of what Racksail installs to people,
// without anyone seeing to it. There are two kinds:
//
//   - the catalog's. Renovate pushes a branch for each item whose recipe
//     names something newer. A few times a day the updates workflow takes
//     those whose turn has come.
//   - the vendors' releases of what Racksail's modules install, such as PHP
//     and MySQL, whose versions and checksums are in the modules' tables.
//     Every day the vendors workflow looks for newer ones of the lines in
//     there, and checks their signatures (package vendors).
//
// Each is tried on a server of its own, and what works goes on main, from
// where it's published. This command does its parts before and after the
// trials, which are test/qemu's:
//
//	go run ./catalog/updates find [-out build/updates] [-item "apps/plex apps/ghost"] [-now | -current]
//	go run ./catalog/updates find -vendors [-out build/updates] [-item "php-8.4 restic"] [-now | -current]
//	go run ./catalog/updates merge [-updates build/updates] [-trials build/trials]
//	go run ./catalog/updates links [-tell]
//
// find writes the updates to try into a directory, and what there is to
// know of all the others. It changes nothing else, so anyone can run it in
// a clone that has Renovate's branches, to see what waits and why. With
// -vendors it puts the vendors' new releases into the modules' tables of the
// clone it runs in. With -current it takes no updates but what there is, to
// see whether all of it still installs: the catalog as main has it, or the
// releases in the tables. merge takes the directory and the trials' logs, and
// changes the repository. links makes sure that what servers download of a
// pinned version is still there, and with -tell keeps an issue about what
// isn't.
//
// They read GitHub's API with the token in GH_TOKEN, which merge needs, and
// take the repository and the run from what GitHub Actions sets.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/catalog/updates/vendors"
	"github.com/vilanobeachflorida/racksail/internal/updates"
)

// updatesFile is where, in the finder's directory, it lists the updates.
const updatesFile = "updates.json"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "updates:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: updates find | merge | links")
	}
	hub := &github{
		client: &http.Client{Timeout: time.Minute},
		api:    cmp.Or(os.Getenv("GITHUB_API_URL"), "https://api.github.com"),
		repo:   cmp.Or(os.Getenv("GITHUB_REPOSITORY"), updates.Repository),
		token:  os.Getenv("GH_TOKEN"),
		pause:  5 * time.Second,
	}
	page := cmp.Or(os.Getenv("GITHUB_SERVER_URL"), "https://github.com") + "/" + hub.repo
	thisRun := page + "/actions/runs/" + os.Getenv("GITHUB_RUN_ID")
	cmd, args := args[0], args[1:]
	flags := flag.NewFlagSet(cmd, flag.ContinueOnError)
	switch cmd {
	case "find":
		out := flags.String("out", "build/updates", "the directory for the updates to try")
		item := flags.String("item", "", "take only these items, such as apps/plex, or lines, such as php-8.4, with spaces between them")
		now := flags.Bool("now", false, "take updates that still wait, too, and those that failed too often")
		current := flags.Bool("current", false, "take what there is already, the catalog as main has it or the releases in the tables here, not the updates")
		releases := flags.Bool("vendors", false, "take the vendors' releases of what the modules install, not the catalog's updates, and put them into the tables here")
		if err := flags.Parse(args); err != nil {
			return err
		}
		f := &finder{repo: repo{dir: "."}, hub: hub, out: *out, only: strings.Fields(*item), now: *now, current: *current, clock: time.Now(), log: stdout}
		if *releases {
			f.lists, f.checks, f.items = vendors.NewClient(hub.token), firstChecks, writeItems
		}
		return findTo(ctx, f, stdout)

	case "merge":
		dir := flags.String("updates", "build/updates", "the directory find wrote")
		logs := flags.String("trials", "build/trials", "the directory with the trials' logs")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if hub.token == "" {
			return errors.New("merge needs a token for GitHub in GH_TOKEN")
		}
		m := &merger{
			checkout: checkout{repo: repo{dir: "."}, dir: *dir, checks: checks, items: writeItems, log: stdout},
			hub:      hub, page: page, run: thisRun,
		}
		return mergeFrom(ctx, m, *logs, stdout)

	case "links":
		tell := flags.Bool("tell", false, "open an issue about what can't be fetched, and close it once all is there")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if *tell && hub.token == "" {
			return errors.New("-tell needs a token for GitHub in GH_TOKEN")
		}
		links, err := pinned("catalog")
		if err != nil {
			return err
		}
		c := &checker{client: &http.Client{}, waits: []time.Duration{5 * time.Minute, 15 * time.Minute, 40 * time.Minute}, log: stdout}
		gone, err := c.gone(ctx, links)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%d of %d pinned downloads are where they should be\n%s", len(links)-len(gone), len(links), listGone(gone))
		switch {
		case *tell:
			return tellGone(ctx, hub, gone, thisRun)
		case len(gone) > 0:
			return errors.New("some pinned downloads can't be fetched")
		}
		return nil
	}
	return fmt.Errorf("unknown command %q", cmd)
}

// trial is what the workflow needs to know of an update to try: the item,
// and a name for its logs.
type trial struct {
	Item string `json:"item"`
	Name string `json:"name"`
}

// findTo writes what the finder finds into its directory, and the trials it
// asks for to the workflow.
func findTo(ctx context.Context, f *finder, stdout io.Writer) error {
	if left, err := os.ReadDir(f.out); err == nil && len(left) > 0 {
		return fmt.Errorf("%s holds the updates of an earlier run; remove it first", f.out)
	}
	if err := os.MkdirAll(f.out, 0o755); err != nil {
		return err
	}
	if f.tool == "" {
		dir, err := os.MkdirTemp("", "racksail-updates-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		f.tool = filepath.Join(dir, "tool")
		if out, err := exec.CommandContext(ctx, "go", "build", "-o", f.tool, "github.com/vilanobeachflorida/racksail/catalog/tool").CombinedOutput(); err != nil {
			return fmt.Errorf("building catalog/tool: %w: %s", err, out)
		}
	}
	found, err := f.find(ctx)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(found, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(f.out, updatesFile), append(data, '\n'), 0o644); err != nil {
		return err
	}
	try := []trial{}
	for _, u := range found {
		if u.State == ready {
			try = append(try, trial{Item: u.item(), Name: path.Base(u.Item)})
		}
	}
	list, err := json.Marshal(try)
	if err != nil {
		return err
	}
	fmt.Fprint(stdout, summary(found))
	return appendTo(os.Getenv("GITHUB_OUTPUT"), "trials="+string(list)+"\n")
}

// mergeFrom has the merger finish what the finder found and the trials
// tried, and leaves a table of it on the run's page.
func mergeFrom(ctx context.Context, m *merger, logs string, stdout io.Writer) error {
	data, err := os.ReadFile(filepath.Join(m.dir, updatesFile))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &m.updates); err != nil {
		return fmt.Errorf("%s: %w", updatesFile, err)
	}
	found, err := trials(logs)
	if err != nil {
		return err
	}
	err = m.finish(ctx, found)
	table := summary(m.updates)
	fmt.Fprint(stdout, table)
	return errors.Join(err, appendTo(os.Getenv("GITHUB_STEP_SUMMARY"), table))
}

// appendTo appends text to one of the files GitHub Actions reads, if there
// is one.
func appendTo(file, text string) error {
	if file == "" {
		return nil
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(text); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
