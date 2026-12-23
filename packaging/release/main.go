// Command release does the parts of publishing a release that need to agree
// with how servers read releases: which channel a version belongs to, what
// a nightly build is called, which release an upgrade test starts from,
// whether a release becomes GitHub's latest, the checksums file, the
// release manifest and the start of the release notes. check-pins compares
// what the install script trusts with what cosign and Sigstore publish, and
// the usb commands see to the images for USB sticks, which are made again
// when Debian fixes something in them.
//
//	go run ./packaging/release channel v1.3.0-beta.1
//	go run ./packaging/release nightly-version -date 20261015 -run 42
//	git tag --list 'v*' | go run ./packaging/release previous -version 1.3.0
//	git tag --list 'v*' | go run ./packaging/release latest -version 1.2.5
//	go run ./packaging/release checksums -dir dist
//	go run ./packaging/release to-sign -dir dist
//	go run ./packaging/release manifest -dir dist -tag v1.2.3 -base-url URL
//	go run ./packaging/release notes -dir dist -tag v1.2.3
//	go run ./packaging/release check-pins [-write]
//	go run ./packaging/release usb-files -dir build/usb-out -out dist [-again]
//	git tag --list 'v*' | go run ./packaging/release usb-releases [-before 1.3.0]
//	git tag --list 'v*' | go run ./packaging/release usb-old
//	go run ./packaging/release usb-fixed -sources racksail-usb-amd64-sources.txt
//	go run ./packaging/release usb-notes -dir dist -tag v1.2.3+20261222 -before FILE
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/updates"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "release:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: release channel | nightly-version | previous | latest | checksums | to-sign | manifest | notes | check-pins | " +
			"usb-files | usb-releases | usb-old | usb-fixed | usb-notes")
	}
	cmd, args := args[0], args[1:]
	flags := flag.NewFlagSet(cmd, flag.ContinueOnError)
	switch cmd {
	case "channel":
		if len(args) != 1 {
			return errors.New("usage: release channel VERSION")
		}
		ch, err := Channel(args[0])
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, ch)
		return nil

	case "nightly-version":
		date := flags.String("date", time.Now().UTC().Format("20060102"), "the build's day, as YYYYMMDD")
		runNumber := flags.Int("run", 0, "the CI run number, which tells builds of one day apart")
		if err := flags.Parse(args); err != nil {
			return err
		}
		out, err := exec.CommandContext(ctx, "git", "tag", "--list", "v*").Output()
		if err != nil {
			return fmt.Errorf("listing tags: %w", err)
		}
		v, err := NightlyVersion(strings.Fields(string(out)), *date, *runNumber)
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, v)
		return nil

	case "previous":
		version := flags.String("version", "", "the version being released")
		channel := flags.String("channel", "", "the channel of the servers that upgrade; the version's own by default")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if *version == "" {
			return errors.New("previous needs -version, and the release tags on its input")
		}
		ch := updates.Channel(*channel)
		if *channel == "" {
			var err error
			if ch, err = Channel(*version); err != nil {
				return err
			}
		}
		tags, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
		if err != nil {
			return err
		}
		tag, err := Previous(strings.Fields(string(tags)), ch, *version)
		if err != nil {
			return err
		}
		if tag != "" {
			fmt.Fprintln(stdout, tag)
		}
		return nil

	case "latest":
		version := flags.String("version", "", "the version being released")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if *version == "" {
			return errors.New("latest needs -version, and the release tags on its input")
		}
		tags, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
		if err != nil {
			return err
		}
		latest, err := Latest(strings.Fields(string(tags)), *version)
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, latest)
		return nil

	case "checksums":
		dir := flags.String("dir", "dist", "the release's directory")
		if err := flags.Parse(args); err != nil {
			return err
		}
		data, err := Checksums(*dir)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(*dir, ChecksumsFile), data, 0o644)

	case "to-sign":
		dir := flags.String("dir", "dist", "the release's directory, with its checksums")
		if err := flags.Parse(args); err != nil {
			return err
		}
		names, err := ToSign(*dir)
		if err != nil {
			return err
		}
		for _, name := range names {
			fmt.Fprintln(stdout, name)
		}
		return nil

	case "manifest":
		dir := flags.String("dir", "dist", "the release's directory, with every artifact signed")
		tag := flags.String("tag", "", "the release's tag, such as v1.2.3")
		base := flags.String("base-url", "", "where the artifacts are downloaded from")
		notes := flags.String("notes", "", "the release notes' address")
		published := flags.String("time", "", "when the release is published, in RFC 3339; now by default")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if *tag == "" || *base == "" {
			return errors.New("manifest needs -tag and -base-url")
		}
		when := time.Now()
		if *published != "" {
			t, err := time.Parse(time.RFC3339, *published)
			if err != nil {
				return err
			}
			when = t
		}
		rel, err := Manifest(*dir, *tag, *base, *notes, when)
		if err != nil {
			return err
		}
		data, err := json.MarshalIndent(rel, "", "  ")
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(*dir, ManifestFile), append(data, '\n'), 0o644)

	case "notes":
		dir := flags.String("dir", "dist", "the release's directory")
		tag := flags.String("tag", "", "the release's tag, such as v1.2.3")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if *tag == "" {
			return errors.New("notes needs -tag")
		}
		names, err := artifacts(*dir)
		if err != nil {
			return err
		}
		notes, err := Notes(*tag, names)
		if err != nil {
			return err
		}
		_, err = io.WriteString(stdout, notes)
		return err

	case "usb-files":
		dir := flags.String("dir", "", "the folder iso/usb/build.sh left the images in")
		out := flags.String("out", "dist", "the release's directory")
		again := flags.Bool("again", false, "the images were made again for a Racksail released before")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if *dir == "" {
			return errors.New("usb-files needs -dir")
		}
		version, err := USBFiles(*dir, *out, *again)
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, version)
		return nil

	case "usb-releases":
		before := flags.String("before", "", "look only at the releases before this version")
		if err := flags.Parse(args); err != nil {
			return err
		}
		list, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
		if err != nil {
			return err
		}
		tags := strings.Fields(string(list))
		if *before != "" {
			if tags, err = USBBefore(tags, *before); err != nil {
				return err
			}
		}
		return json.NewEncoder(stdout).Encode(append([]USBRelease{}, USBReleases(tags)...))

	case "usb-old":
		if err := flags.Parse(args); err != nil {
			return err
		}
		tags, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
		if err != nil {
			return err
		}
		for _, tag := range USBOld(strings.Fields(string(tags))) {
			fmt.Fprintln(stdout, tag)
		}
		return nil

	case "usb-fixed":
		sources := flags.String("sources", "", "the list of source packages published with the images")
		mirror := flags.String("mirror", "https://deb.debian.org/debian-security", "the mirror of Debian's security updates to read")
		if err := flags.Parse(args); err != nil {
			return err
		}
		have, err := os.ReadFile(*sources)
		if err != nil {
			return err
		}
		security, err := SecurityUpdates(ctx, &http.Client{Timeout: 5 * time.Minute}, *mirror)
		if err != nil {
			return err
		}
		fixes, err := Fixed(have, security)
		if err != nil {
			return err
		}
		for _, f := range fixes {
			fmt.Fprintln(stdout, f.Source, f.From, f.To)
		}
		return nil

	case "usb-notes":
		dir := flags.String("dir", "dist", "the release's directory")
		tag := flags.String("tag", "", "the release's tag, such as v1.2.3+20261222")
		before := flags.String("before", "", "the list of source packages published with the images before, if there is one")
		if err := flags.Parse(args); err != nil {
			return err
		}
		names, err := artifacts(*dir)
		if err != nil {
			return err
		}
		after, err := os.ReadFile(filepath.Join(*dir, SourcesFile))
		if err != nil {
			return err
		}
		var was []byte
		if *before != "" {
			if was, err = os.ReadFile(*before); err != nil {
				return err
			}
		}
		notes, err := USBNotes(*tag, names, was, after)
		if err != nil {
			return err
		}
		_, err = io.WriteString(stdout, notes)
		return err

	case "check-pins":
		pins := pinFiles{Script: "packaging/install.sh", TUFRoot: SigstoreRootFile}
		flags.StringVar(&pins.Script, "script", pins.Script, "the install script")
		flags.StringVar(&pins.TUFRoot, "sigstore-root", pins.TUFRoot, "the version of Sigstore's TUF root to start from")
		write := flags.Bool("write", false, "write cosign's published checksums and Sigstore's current trusted root into the script, "+
			"and the newest TUF root into -sigstore-root")
		cosignBase := flags.String("cosign-releases", "https://github.com/sigstore/cosign/releases/download", "where cosign's releases are")
		tuf := flags.String("sigstore-tuf", SigstoreTUF, "Sigstore's TUF repository")
		if err := flags.Parse(args); err != nil {
			return err
		}
		return checkPins(ctx, http.DefaultClient, pins, *cosignBase, *tuf, *write, stdout)
	}
	return fmt.Errorf("unknown command %q", cmd)
}

// pinFiles are the files check-pins reads and, with -write, updates.
type pinFiles struct {
	// Script is the install script, which pins cosign and Sigstore's
	// trusted root by their checksums.
	Script string
	// TUFRoot is the version of Sigstore's TUF root to start from.
	TUFRoot string
}

// checkPins compares what the install script trusts with what cosign and
// Sigstore publish, or with write, brings the script up to date. Sigstore's
// trusted root is only believed when its TUF repository's signatures lead to
// it from the TUF root in pins.TUFRoot, which write moves on to the newest.
func checkPins(ctx context.Context, client *http.Client, pins pinFiles, cosignBase, tuf string, write bool, stdout io.Writer) error {
	data, err := os.ReadFile(pins.Script)
	if err != nil {
		return err
	}
	version, sums, err := CosignPins(data)
	if err != nil {
		return err
	}
	pinned, err := SigstoreRootPin(data)
	if err != nil {
		return err
	}
	tufRoot, err := os.ReadFile(pins.TUFRoot)
	if err != nil {
		return err
	}
	published, err := fetch(ctx, client, cosignBase+"/"+version+"/cosign_checksums.txt")
	if err != nil {
		return err
	}
	root, err := CurrentTrustedRoot(ctx, client, tuf, tufRoot, time.Now())
	if err != nil {
		return fmt.Errorf("reading Sigstore's trusted root from %s: %w", tuf, err)
	}
	if write {
		updated, err := UpdateCosignPins(data, published)
		if err != nil {
			return err
		}
		if updated, err = UpdateSigstoreRootPin(updated, root.SHA256); err != nil {
			return err
		}
		if err := os.WriteFile(pins.Script, updated, 0o755); err != nil {
			return err
		}
		if !bytes.Equal(root.TUFRoot, tufRoot) {
			if err := os.WriteFile(pins.TUFRoot, root.TUFRoot, 0o644); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "%s now holds version %d of Sigstore's TUF root\n", pins.TUFRoot, root.TUFVersion)
		}
		return nil
	}
	errs := []error{CheckCosignPins(sums, published)}
	if pinned != root.SHA256 {
		errs = append(errs, fmt.Errorf("the install script pins Sigstore's trusted root %s, but Sigstore's current one is %s", pinned, root.SHA256))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%w; run go run ./packaging/release check-pins -write", err)
	}
	fmt.Fprintf(stdout, "the install script's cosign %s checksums match the release, and it pins Sigstore's current trusted root, "+
		"which version %d of Sigstore's TUF root vouches for\n", version, root.TUFVersion)
	return nil
}

func fetch(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}
