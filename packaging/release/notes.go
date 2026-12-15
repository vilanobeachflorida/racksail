package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/updates"
)

// Site is where the documentation is published, which the release notes
// link to.
const Site = "https://vilanobeachflorida.github.io/racksail/"

// NightlyBuildsKept is how many nightly builds the release workflow keeps
// on GitHub; it deletes older ones.
const NightlyBuildsKept = 14

// Notes is the start of a release's notes on GitHub, which GitHub's own
// list of changes follows: what the release is, which of its files to
// download for what, and how to check a download. It names only files the
// release has, from files.
func Notes(tag string, files []string) (string, error) {
	ch, err := Channel(tag)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(tag, "v") {
		return "", fmt.Errorf("release tags start with v: %s", tag)
	}
	id, err := updates.Identity(tag)
	if err != nil {
		return "", err
	}
	version := strings.TrimPrefix(tag, "v")
	has := func(name string) bool { return slices.Contains(files, name) }
	var b strings.Builder

	switch ch {
	case updates.Stable:
		b.WriteString("A stable release of Racksail, for servers people depend on.\n")
	case updates.Beta:
		kind := "A beta"
		if strings.Contains(version, "-rc.") {
			kind = "A release candidate"
		}
		fmt.Fprintf(&b, "%s of Racksail, for trying the next release early. It's on the beta channel.\n", kind)
	case updates.Nightly:
		fmt.Fprintf(&b, "A nightly build of Racksail, made from `main` for testing and development. "+
			"Only the %d newest nightly builds are kept, so links to this one stop working once %[1]d newer builds are out.\n", NightlyBuildsKept)
	}

	b.WriteString("\n## Which file to download\n\n")
	iso := func(arch, suffix string) string { return "racksail-" + version + "-" + arch + suffix + ".iso" }
	if names := present(has, iso("amd64", ""), iso("arm64", "")); len(names) > 0 {
		fmt.Fprintf(&b, "- **A machine you can boot from a USB stick or an ISO**: %s. "+
			"The installer erases the disks you choose and installs Debian 13 with Racksail; see [Install from the ISO](%sinstall/iso/).\n",
			alternatives(names, "for Arm machines with UEFI"), Site)
	}
	if names := present(has, iso("amd64", "-firmware"), iso("arm64", "-firmware")); len(names) > 0 {
		fmt.Fprintf(&b, "- **Hardware whose network card, disks or Wi-Fi need firmware that isn't free software**: %s, "+
			"the same installer with Debian's non-free firmware.\n", alternatives(names, ""))
	}
	if has("install.sh") {
		command := "sudo sh install.sh"
		if ch != updates.Stable {
			command += " --channel " + string(ch)
		}
		fmt.Fprintf(&b, "- **A server that already runs a fresh Debian 13**, such as a cloud server: `install.sh`, "+
			"which installs the newest release on the channel you give it after checking its signatures; see [Convert an existing server](%sinstall/existing-server/).\n\n"+
			"  ```sh\n  curl -fsSLO https://github.com/%s/releases/download/%s/install.sh\n  %s\n  ```\n\n",
			Site, updates.Repository, tag, command)
	}
	deb := func(arch string) string { return "racksail_" + version + "_" + arch + ".deb" }
	if names := present(has, deb("amd64"), deb("arm64")); len(names) > 0 {
		fmt.Fprintf(&b, "- **A Debian 13 server, with apt**: %s; see [With the Debian package](%sinstall/existing-server/#with-the-debian-package).\n",
			alternatives(names, ""), Site)
	}
	if names := present(has, "racksail-linux-amd64", "racksail-linux-arm64"); len(names) > 0 {
		verb := "are"
		if len(names) == 1 {
			verb = "is"
		}
		fmt.Fprintf(&b, "\n%s %s the binary alone, which `install.sh` downloads itself.", code(names), verb)
	}
	var others []string
	if slices.ContainsFunc(files, func(f string) bool { return strings.HasSuffix(f, ".tar.gz") }) {
		others = append(others, "the `.tar.gz` files are the official catalog's add-ons")
	}
	if slices.ContainsFunc(files, func(f string) bool { return strings.HasSuffix(f, ".spdx.json") }) {
		others = append(others, "the `.spdx.json` files software bills of materials")
	}
	if has("third-party-licenses.txt") {
		others = append(others, "`third-party-licenses.txt` the licenses of everything built into the binary")
	}
	if len(others) > 0 {
		s := others[0]
		if len(others) > 1 {
			s = strings.Join(others[:len(others)-1], ", ") + " and " + others[len(others)-1]
		}
		fmt.Fprintf(&b, " %s%s.", strings.ToUpper(s[:1]), s[1:])
	}
	b.WriteString("\n")

	fmt.Fprintf(&b, "\n## Check a download\n\n"+
		"`SHA256SUMS` lists the checksum of every file, and each `.sigstore.json` file is the Sigstore signature of the file it's named after, made by Racksail's release workflow. "+
		"With [cosign](https://docs.sigstore.dev/cosign/system_config/installation/), check that the workflow signed the checksums, then that your downloads match them:\n\n"+
		"```sh\ncosign verify-blob --bundle SHA256SUMS.sigstore.json \\\n  --certificate-identity %s \\\n  --certificate-oidc-issuer %s SHA256SUMS\n"+
		"sha256sum --check --ignore-missing SHA256SUMS\n```\n\n"+
		"[Check a download](%sinstall/download/#check-a-download) says more, and the [Download page](%sinstall/download/) links the newest release's files.\n\n",
		id.Subject, id.Issuer, Site, Site)
	return b.String(), nil
}

// present returns the names has finds, in order.
func present(has func(string) bool, names ...string) []string {
	var out []string
	for _, n := range names {
		if has(n) {
			out = append(out, n)
		}
	}
	return out
}

// alternatives names one file, or two as the first or the second, the
// second for what note says when there is a note.
func alternatives(names []string, note string) string {
	if len(names) == 1 {
		return "`" + names[0] + "`"
	}
	if note == "" {
		return "`" + names[0] + "` or `" + names[1] + "`"
	}
	return "`" + names[0] + "`, or `" + names[1] + "` " + note
}

// code names files as code, joined with "and".
func code(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = "`" + n + "`"
	}
	if len(quoted) == 1 {
		return quoted[0]
	}
	return strings.Join(quoted[:len(quoted)-1], ", ") + " and " + quoted[len(quoted)-1]
}
