// Command publish prebuilds the builder's popular recipes and publishes
// them to the GitHub Container Registry, as Racksail's builds workflow,
// .github/workflows/builds.yml, runs it:
//
//	go run ./modules/builder/publish plan >> "$GITHUB_OUTPUT"
//	publish roots -arch amd64 HASH...     (as root, in a Debian 13 container)
//	sudo publish build -arch amd64 -out dist HASH...
//	cosign sign-blob --yes --bundle dist/HASH-amd64.tar.gz.sigstore.json dist/HASH-amd64.tar.gz
//	publish push -dir dist
//	publish index -dir dist
//
// plan lists the popular recipes the registry has no bundle of, as the
// workflow's build matrix. roots makes the build roots the recipes need
// with mmdebstrap, as a server makes them: run in a Debian 13 container,
// whose apt checks the signatures of old snapshots as of when they were
// made, as a server's does. build compiles recipes on this machine with
// the agent's own operations, in the same build roots and sandbox as a
// server, and packs each bundle as a layer. push checks each layer's
// signature as servers will and uploads it with its manifest, and index
// tags each recipe hash with the manifests of its architectures, which is
// what servers look up.
//
// The registry's credentials are read from REGISTRY_USERNAME and
// REGISTRY_PASSWORD; without them, plan reads the registry anonymously.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system/linux"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/internal/updates/sigstore"
	"github.com/vilanobeachflorida/racksail/modules/builder"
	"github.com/vilanobeachflorida/racksail/modules/builder/oci"
)

const usage = `Prebuilds the builder's popular recipes and publishes them.

Commands:
  plan    list the recipes the registry lacks as a build matrix, for $GITHUB_OUTPUT
  roots   make the build roots of recipes with mmdebstrap; needs root, and Debian 13's apt
  build   compile recipes on this machine and pack their bundles; needs root
  push    check the signed layers in a directory and upload them
  index   tag each recipe hash with the manifests of its architectures

Run "publish COMMAND -h" for a command's flags.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if errors.Is(err, errUsage) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

var errUsage = errors.New("see the usage above")

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return errUsage
	}
	cmd, args := args[0], args[1:]
	switch cmd {
	case "plan":
		return runPlan(ctx, args, stdout, stderr)
	case "roots":
		return runRoots(ctx, args, stdout, stderr)
	case "build":
		return runBuild(ctx, args, stdout, stderr)
	case "push":
		return runPush(ctx, args, stdout, stderr)
	case "index":
		return runIndex(ctx, args, stdout, stderr)
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, usage)
		return nil
	}
	fmt.Fprintf(stderr, "unknown command %q\n\n%s", cmd, usage)
	return errUsage
}

func newFlags(name string, stderr io.Writer) (*flag.FlagSet, *string) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	registry := flags.String("registry", builder.DefaultRegistry, "the repository bundles are published to")
	return flags, registry
}

func parse(flags *flag.FlagSet, args []string) error {
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errUsage
	}
	return nil
}

// httpClient is long-suffering: a bundle is tens of megabytes.
var httpClient = &http.Client{Timeout: 30 * time.Minute}

func client() *oci.Client {
	return &oci.Client{HTTP: httpClient, Username: os.Getenv("REGISTRY_USERNAME"), Password: os.Getenv("REGISTRY_PASSWORD")}
}

func runPlan(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags, registry := newFlags("plan", stderr)
	if err := parse(flags, args); err != nil {
		return err
	}
	repo, err := oci.ParseRepository(*registry)
	if err != nil {
		return err
	}
	targets, err := missing(ctx, client(), repo, builder.PopularRecipes())
	if err != nil {
		return err
	}
	jobs := plan(targets)
	for _, t := range targets {
		fmt.Fprintf(stderr, "to build: %s for %s, %s\n", t.Recipe.Title(), t.Arch, t.Hash)
	}
	fmt.Fprintf(stderr, "%d builds in %d jobs\n", len(targets), len(jobs))
	matrix, _ := json.Marshal(map[string][]job{"include": jobs})
	fmt.Fprintf(stdout, "matrix=%s\ncount=%d\n", matrix, len(jobs))
	return nil
}

// recipesOf returns the popular recipes of the hashes given.
func recipesOf(hashes []string) ([]builder.RecipeContent, error) {
	recipes := popular()
	var out []builder.RecipeContent
	for _, hash := range hashes {
		c, ok := recipes[hash]
		if !ok {
			return nil, fmt.Errorf("%s isn't the hash of a popular recipe", hash)
		}
		out = append(out, c)
	}
	return out, nil
}

func runRoots(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("roots", flag.ContinueOnError)
	flags.SetOutput(stderr)
	arch := flags.String("arch", "", "the architecture of this machine: amd64 or arm64")
	if err := parse(flags, args); err != nil {
		return err
	}
	if *arch != builder.AMD64 && *arch != builder.ARM64 {
		fmt.Fprintln(stderr, "roots needs -arch amd64 or -arch arm64")
		return errUsage
	}
	todo, err := recipesOf(flags.Args())
	if err != nil {
		return err
	}
	if len(todo) == 0 {
		fmt.Fprintln(stderr, "roots needs the hashes of the recipes whose roots to make")
		return errUsage
	}
	if os.Geteuid() != 0 {
		return errors.New("build roots are made as the agent makes them, as root")
	}
	// Making a root needs no systemd, which a container has none of.
	backend := linux.NewWith(linux.Options{Root: "/", Runner: &linux.OSRunner{Accounts: linux.AccountIDs("/")}, HTTP: httpClient})
	_, err = roots(ctx, agent.NewLocal(backend, nil), todo, *arch, stdout)
	return err
}

func runBuild(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("build", flag.ContinueOnError)
	flags.SetOutput(stderr)
	arch := flags.String("arch", "", "the architecture of this machine: amd64 or arm64")
	out := flags.String("out", "dist", "directory the layers are written to")
	jobs := flags.Int("jobs", runtime.NumCPU(), "compile jobs at once")
	memory := flags.Int("memory", 12288, "the most memory a build may use, in MB")
	minutes := flags.Int("minutes", 300, "how long a build may take, in minutes")
	if err := parse(flags, args); err != nil {
		return err
	}
	if *arch != builder.AMD64 && *arch != builder.ARM64 {
		fmt.Fprintln(stderr, "build needs -arch amd64 or -arch arm64")
		return errUsage
	}
	todo, err := recipesOf(flags.Args())
	if err != nil {
		return err
	}
	if len(todo) == 0 {
		fmt.Fprintln(stderr, "build needs the hashes of the recipes to build")
		return errUsage
	}
	if os.Geteuid() != 0 {
		return errors.New("builds run as the agent's operations do, as root; run build with sudo")
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	backend, err := linux.New(ctx)
	if err != nil {
		return err
	}
	c := agent.NewLocal(backend, nil)
	o := buildOptions{Arch: *arch, Jobs: max(1, min(*jobs, 64)), MemoryMB: *memory, Minutes: *minutes, Open: openDir, Out: *out, Every: time.Second}
	_, err = build(ctx, c, todo, o, stdout)
	return err
}

func runPush(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags, registry := newFlags("push", stderr)
	dir := flags.String("dir", "dist", "directory holding the layers and their signatures")
	if err := parse(flags, args); err != nil {
		return err
	}
	repo, err := oci.ParseRepository(*registry)
	if err != nil {
		return err
	}
	root, err := pinnedRoot(ctx)
	if err != nil {
		return err
	}
	_, err = push(ctx, client(), repo, *dir, root, builder.BuildsIdentity, stdout)
	return err
}

func runIndex(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags, registry := newFlags("index", stderr)
	dir := flags.String("dir", "dist", "directory holding the descriptors push wrote")
	if err := parse(flags, args); err != nil {
		return err
	}
	repo, err := oci.ParseRepository(*registry)
	if err != nil {
		return err
	}
	_, err = index(ctx, client(), repo, *dir, stdout)
	return err
}

// pinnedRoot fetches the Sigstore trusted root this version of Racksail
// pins, which servers check bundles against.
func pinnedRoot(ctx context.Context) (*sigstore.TrustedRoot, error) {
	url := updates.SigstoreTUF + "/targets/" + updates.SigstoreRootSHA256 + ".trusted_root.json"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching Sigstore's trusted root: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetching Sigstore's trusted root: %s answered %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	return updates.PinnedRoot(data)
}
