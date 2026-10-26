package network

import (
	"context"
	"errors"
	"net"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// sshdConfig is OpenSSH's server configuration, which Debian's has include
// the files of sshd_config.d.
const sshdConfig = "/etc/ssh/sshd_config"

// SSHPortsResult is the ports sshd listens on.
type SSHPortsResult struct {
	// Ports are those sshd_config names, in the order it names them; 22,
	// sshd's own default, when it names none.
	Ports []int `json:"ports" doc:"The ports sshd listens on, as its configuration names them"`
	// Configured is false when there is no sshd_config to read, and Ports
	// is sshd's default.
	Configured bool `json:"configured" doc:"Whether an sshd_config named the ports"`
}

// SSHPorts reads which ports sshd listens on, so the firewall Racksail sets
// up on its first start lets SSH in where it really is.
var SSHPorts = agent.Register(agent.Def[agent.Empty, SSHPortsResult]{
	Name:    "network.SSHPorts",
	Summary: "Find the ports SSH listens on",
	Description: "Reads OpenSSH's server configuration, " + sshdConfig + " and the files it includes, and answers with the ports sshd " +
		"listens on, from its Port and ListenAddress lines; 22 when it names none.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (SSHPortsResult, error) {
		files := env.System.Files
		read := func(p string) ([]byte, error) { return files.ReadFile(ctx, p, 1<<20) }
		list := func(dir string) ([]string, error) {
			entries, err := files.ReadDir(ctx, dir)
			if err != nil {
				return nil, err
			}
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, path.Base(e.Path))
			}
			return names, nil
		}
		ports, err := ReadSSHPorts(read, list)
		if errors.Is(err, system.ErrNotFound) {
			return SSHPortsResult{Ports: []int{defaultSSHPort}}, nil
		}
		if err != nil {
			return SSHPortsResult{}, err
		}
		if len(ports) == 0 {
			return SSHPortsResult{Ports: []int{defaultSSHPort}, Configured: true}, nil
		}
		return SSHPortsResult{Ports: ports, Configured: true}, nil
	},
})

// maxIncludeDepth bounds how deep Include lines are followed, as sshd
// itself refuses to go on forever.
const maxIncludeDepth = 8

// ReadSSHPorts finds the ports sshd_config names, following its Include
// lines as sshd does: relative paths are under /etc/ssh, and the files a
// pattern matches are read in the order of their names. Port lines can't
// be in Match blocks, so reading stops at the first one. read returns a
// file's contents and list a directory's names; a missing sshd_config is
// system.ErrNotFound.
func ReadSSHPorts(read func(path string) ([]byte, error), list func(dir string) ([]string, error)) ([]int, error) {
	var ports []int
	add := func(p int) {
		if p > 0 && p <= 65535 && !slices.Contains(ports, p) {
			ports = append(ports, p)
		}
	}
	var walk func(file string, depth int, top bool) (bool, error)
	walk = func(file string, depth int, top bool) (bool, error) {
		data, err := read(file)
		if err != nil {
			if top {
				return false, err
			}
			return false, nil
		}
		for _, line := range strings.Split(string(data), "\n") {
			if i := strings.IndexByte(line, '#'); i >= 0 {
				line = line[:i]
			}
			fields := strings.Fields(strings.ReplaceAll(line, "=", " "))
			if len(fields) < 2 {
				continue
			}
			switch strings.ToLower(fields[0]) {
			case "match":
				return true, nil
			case "port":
				if n, err := strconv.Atoi(fields[1]); err == nil {
					add(n)
				}
			case "listenaddress":
				if _, port, err := net.SplitHostPort(fields[1]); err == nil {
					if n, err := strconv.Atoi(port); err == nil {
						add(n)
					}
				}
			case "include":
				if depth >= maxIncludeDepth {
					continue
				}
				for _, pattern := range fields[1:] {
					if !path.IsAbs(pattern) {
						pattern = path.Join("/etc/ssh", pattern)
					}
					for _, match := range includeMatches(pattern, list) {
						stop, err := walk(match, depth+1, false)
						if err != nil || stop {
							return stop, err
						}
					}
				}
			}
		}
		return false, nil
	}
	if _, err := walk(sshdConfig, 0, true); err != nil {
		return nil, err
	}
	return ports, nil
}

// includeMatches lists the files an Include pattern names, sorted, as
// glob(3) gives them to sshd. Only the last part of a path may be a
// pattern, as in Debian's sshd_config.d/*.conf.
func includeMatches(pattern string, list func(dir string) ([]string, error)) []string {
	dir, base := path.Split(pattern)
	if !strings.ContainsAny(base, "*?[") {
		return []string{pattern}
	}
	names, err := list(path.Clean(dir))
	if err != nil {
		return nil
	}
	var out []string
	for _, n := range names {
		if ok, err := path.Match(base, n); err == nil && ok {
			out = append(out, path.Join(dir, n))
		}
	}
	slices.Sort(out)
	return out
}
