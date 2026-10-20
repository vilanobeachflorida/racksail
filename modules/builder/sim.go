package builder

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The simulated server knows the builder's software: mmdebstrap makes a
// root with the files builds look for, and a build's transient unit runs
// the way its script would, writing the bundle a real build installs and
// logging its steps to the journal under the build's unit. The simulated
// systemd-run, which other parts of Racksail run too, hands the builder
// only the units whose names its builds have.
func init() {
	sim.RegisterPackage("mmdebstrap", sim.PackageInfo{Version: "1.5.7-1+deb13u1", DownloadBytes: 160 << 10, InstalledBytes: 620 << 10})
	sim.RegisterProgram(programMmdebstrap, simMmdebstrap)
	sim.RegisterTransient("racksail-build-", simBuild)
}

func simExit(code int, format string, args ...any) (system.Output, error) {
	return system.Output{ExitCode: code, Stderr: []byte(fmt.Sprintf(format, args...) + "\n")}, nil
}

// simMmdebstrap makes a directory that looks like a Debian root of the
// suite asked for.
func simMmdebstrap(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	var operands []string
	for _, a := range cmd.Args {
		if !strings.HasPrefix(a, "--") {
			operands = append(operands, a)
		}
	}
	if len(operands) < 2 {
		return simExit(1, "E: need a suite and a target")
	}
	suite, target := operands[0], operands[1]
	var deb *DebianRelease
	for i := range debianReleases {
		if debianReleases[i].Codename == suite {
			deb = &debianReleases[i]
		}
	}
	if deb == nil {
		return simExit(1, "E: unknown suite %s", suite)
	}
	files := m.Backend().Files
	if _, err := files.Stat(ctx, target); err == nil {
		return simExit(1, "E: %s already exists", target)
	}
	for _, dir := range []string{target, target + "/etc", target + "/usr", target + "/usr/bin", target + "/tmp", target + "/var", target + "/var/tmp", target + "/build"} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
			return system.Output{}, err
		}
	}
	if err := files.WriteFile(ctx, target+"/etc/debian_version", []byte(deb.Version+"\n"), 0o644, system.Owner{}); err != nil {
		return system.Output{}, err
	}
	for _, bin := range []string{"gcc", "make", "patchelf", "tar"} {
		if err := files.WriteFile(ctx, target+"/usr/bin/"+bin, []byte("ELF"), 0o755, system.Owner{}); err != nil {
			return system.Output{}, err
		}
	}
	return system.Output{Stdout: []byte("I: Debian " + deb.Version + " (" + suite + ") is ready in " + target + "\n")}, nil
}

// simBuild runs a build as its script would: it reads the build's plan
// from the work directory, logs the script's steps, the last of which says
// it is done, and writes what the build installs into the writable prefix.
func simBuild(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
	unit := u.Unit
	var prefixBind string
	for _, b := range u.Properties["BindPaths"] {
		if strings.Contains(b, "/prefix:") {
			prefixBind = b
		}
	}
	if !u.Wait || prefixBind == "" || !slices.Equal(u.Command, []string{"/bin/sh", "/build/build.sh"}) {
		return simExit(1, "Failed to start transient service unit: %s isn't a build", unit)
	}
	out, _, _ := strings.Cut(prefixBind, ":")
	work := path.Dir(out)
	files := m.Backend().Files
	data, err := files.ReadFile(ctx, work+"/build.json", 1<<20)
	if err != nil {
		return simExit(1, "Failed to read the build: %v", err)
	}
	var p BuildPlan
	if err := json.Unmarshal(data, &p); err != nil {
		return simExit(1, "Failed to read the build: %v", err)
	}
	script, err := files.ReadFile(ctx, work+"/build.sh", 1<<20)
	if err != nil {
		return simExit(1, "Failed to read the build script: %v", err)
	}
	for _, line := range strings.Split(string(script), "\n") {
		if err := ctx.Err(); err != nil {
			return system.Output{}, err
		}
		if step, ok := strings.CutPrefix(line, "step "); ok {
			m.Log(unit, system.PriorityInfo, "==> "+strings.Trim(step, "'"))
		}
	}
	write := func(name, content string, perm fs.FileMode) error {
		full := path.Join(out, name)
		if err := mkdirAll(ctx, files, path.Dir(full), 0o755, system.Owner{User: builderUser, Group: builderUser}); err != nil {
			return err
		}
		return files.WriteFile(ctx, full, []byte(content), perm, system.Owner{User: builderUser, Group: builderUser})
	}
	c := p.Recipe
	switch c.Runtime {
	case PHP:
		for _, prog := range []string{"bin/php", "sbin/php-fpm"} {
			name := path.Base(prog)
			_ = write("libexec/"+name, "ELF "+name+" "+c.Version, 0o755)
			_ = write(prog, "#!/bin/sh\n# Runs "+name+" from this bundle, wherever it is.\n", 0o755)
		}
		_ = write("bin/phpize", "#!/bin/sh\n", 0o755)
		_ = write("etc/php.ini", "; php.ini-production\n", 0o644)
		extdir := "${" + phpRootVar + "}/lib/php/extensions/no-debug-non-zts"
		load := []string{"; The extensions this build loads, from wherever the bundle is.", `extension_dir = "` + extdir + `"`}
		for _, e := range p.Extensions {
			if e.Module == "" {
				continue
			}
			_ = write("lib/php/extensions/no-debug-non-zts/"+e.Module+".so", "ELF "+e.Module, 0o755)
			if e.Zend {
				load = append(load, `zend_extension = "`+extdir+"/"+e.Module+`.so"`)
			} else {
				load = append(load, "extension = "+e.Module+".so")
			}
		}
		_ = write("etc/conf.d/10-extensions.ini", strings.Join(load, "\n")+"\n", 0o644)
		if len(c.Ini) > 0 {
			var lines []string
			for _, k := range sortedKeys(c.Ini) {
				lines = append(lines, k+" = \""+c.Ini[k]+"\"")
			}
			_ = write("etc/conf.d/90-defaults.ini", strings.Join(lines, "\n")+"\n", 0o644)
		}
	case Node:
		_ = write("bin/node", "ELF node "+c.Version, 0o755)
	case Python:
		_ = write("bin/python3", "ELF python "+c.Version, 0o755)
	case Ruby:
		_ = write("bin/ruby", "ELF ruby "+c.Version, 0o755)
	}
	if !p.Binary {
		_ = write("lib/racksail/libssl.so.3", "ELF libssl", 0o644)
	}
	return system.Output{}, nil
}
