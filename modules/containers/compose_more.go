package containers

import (
	"fmt"
	"path"
	"strings"
)

// What compose files share between services and files next to them: a
// service extending another of the same file, files of variables, secrets
// and configs kept as files in the stack's data directory, which is the
// compose file's directory, and services sharing another's network.

// ComposeEnvFile is a file of variables a service reads, a path relative
// to the compose file: one in the stack's data directory, or .env, which
// is the stack's own variables, as a .env file next to a compose file
// would hold them.
type ComposeEnvFile struct {
	Path     string `json:"path"`
	Required bool   `json:"required"`
}

// dotEnv is the env file the stack's variables stand for.
const dotEnv = ".env"

// IsStackVariables reports whether the file is the stack's own variables.
func (f ComposeEnvFile) IsStackVariables() bool { return f.Path == dotEnv }

// relativePath checks a path of a file next to the compose file, which
// must stay in the stack's data directory, and returns it cleaned.
func relativePath(p string) (string, error) {
	if p == "" {
		return "", fmt.Errorf("it names no file")
	}
	if path.IsAbs(p) || strings.HasPrefix(p, "~") {
		return "", fmt.Errorf("%s isn't a path relative to the compose file, in the stack's directory", p)
	}
	rel := path.Clean(p)
	if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("%s leaves the stack's directory", p)
	}
	return rel, nil
}

// parseEnvFiles reads env_file: a path, a list of them, or a list of
// mappings with path and required.
func parseEnvFiles(v any) ([]ComposeEnvFile, error) {
	var items []any
	switch t := v.(type) {
	case string:
		items = []any{t}
	case []any:
		items = t
	default:
		return nil, fmt.Errorf("it must be a path or a list")
	}
	var out []ComposeEnvFile
	for _, item := range items {
		f := ComposeEnvFile{Required: true}
		switch t := item.(type) {
		case string:
			f.Path = t
		case map[string]any:
			f.Path = scalar(t["path"])
			if r, ok := t["required"]; ok {
				f.Required = truth(r)
			}
			if format := scalar(t["format"]); format != "" && format != "raw" {
				return nil, fmt.Errorf("the format %q of %s isn't one stacks read", format, f.Path)
			}
		default:
			return nil, fmt.Errorf("%v isn't a file", item)
		}
		rel, err := relativePath(f.Path)
		if err != nil {
			return nil, err
		}
		f.Path = rel
		out = append(out, f)
	}
	return out, nil
}

// fileObject is a secret or a config of the file's top level: a file in
// the stack's directory, or one the stack writes there from the file's
// content: or one of the stack's variables.
type fileObject struct {
	file    string
	content *string
}

// generatedDir is where in the stack's directory the stack writes the
// secrets and configs it has the contents of.
const generatedDir = ".compose"

// parseFileObjects reads the top-level secrets or configs; vars are the
// stack's variables, which secrets and configs may come from.
func parseFileObjects(v any, kind string, vars map[string]string) (map[string]fileObject, error) {
	out := map[string]fileObject{}
	if v == nil {
		return out, nil
	}
	defs, ok := v.(map[string]any)
	if !ok {
		return nil, composeErr("its %s must be a mapping", kind)
	}
	for _, name := range sortedKeys(defs) {
		def, _ := defs[name].(map[string]any)
		generated := path.Join(generatedDir, kind, name)
		switch {
		case def == nil:
			return nil, composeErr("the %s %s says nothing about where it comes from", singular(kind), name)
		case truth(def["external"]):
			return nil, composeErr("the %s %s is external, which only a swarm has; keep it in a file in the stack's directory, or in one of the stack's variables", singular(kind), name)
		case def["file"] != nil:
			rel, err := relativePath(scalar(def["file"]))
			if err != nil {
				return nil, composeErr("the %s %s: %s", singular(kind), name, err)
			}
			out[name] = fileObject{file: rel}
		case (def["environment"] != nil || def["content"] != nil) && (path.Base(name) != name || name == "." || name == ".."):
			return nil, composeErr("the %s %s needs a name that can name a file", singular(kind), name)
		case def["environment"] != nil:
			variable := scalar(def["environment"])
			value, set := vars[variable]
			if !set {
				return nil, composeErr("the %s %s comes from the variable %s, which the stack doesn't set", singular(kind), name, variable)
			}
			out[name] = fileObject{file: generated, content: &value}
		case def["content"] != nil && kind == "configs":
			content := scalar(def["content"])
			out[name] = fileObject{file: generated, content: &content}
		default:
			return nil, composeErr("the %s %s doesn't come from a file or a variable; stacks read %s from files in the stack's directory, from the stack's variables, and configs from their content", singular(kind), name, kind)
		}
	}
	return out, nil
}

func singular(kind string) string { return strings.TrimSuffix(kind, "s") }

// fileMounts turns a service's secrets or configs into the files it
// mounts, read-only: secrets in /run/secrets, configs at the root unless
// their target says otherwise.
func fileMounts(v any, kind string, defined map[string]fileObject, warn func(string, ...any)) ([]ComposeMount, error) {
	items, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("they must be a list")
	}
	var out []ComposeMount
	for _, item := range items {
		var source, target string
		switch t := item.(type) {
		case string:
			source = t
		case map[string]any:
			source, target = scalar(t["source"]), scalar(t["target"])
			if t["uid"] != nil || t["gid"] != nil || t["mode"] != nil {
				warn("the owner and mode of the %s %s are left out: the file keeps its own", singular(kind), source)
			}
		default:
			return nil, fmt.Errorf("%v isn't a %s", item, singular(kind))
		}
		obj, ok := defined[source]
		if !ok {
			return nil, fmt.Errorf("the %s %s isn't defined in the file's %s", singular(kind), source, kind)
		}
		switch {
		case target == "" && kind == "secrets":
			target = "/run/secrets/" + source
		case target == "":
			target = "/" + source
		case !path.IsAbs(target) && kind == "secrets":
			target = "/run/secrets/" + target
		case !path.IsAbs(target):
			return nil, fmt.Errorf("the target of the config %s must be an absolute path", source)
		}
		out = append(out, ComposeMount{Type: MountBind, Source: "./" + obj.file, Target: path.Clean(target), ReadOnly: true, File: true, Content: obj.content})
	}
	return out, nil
}

// sharedNetwork is the service whose network a service shares, for
// network_mode: service:<name>.
func (s ComposeService) sharedNetwork() (string, bool) {
	return strings.CutPrefix(s.NetworkMode, "service:")
}

// onHostNetwork reports whether a service runs on the server's network,
// itself or through the service whose network it shares.
func (p *Project) onHostNetwork(name string) bool {
	for hops := 0; hops <= len(p.Services); hops++ {
		svc, ok := p.Service(name)
		if !ok {
			return false
		}
		other, shares := svc.sharedNetwork()
		if !shares {
			return svc.NetworkMode == "host"
		}
		name = other
	}
	return false
}

// webPort is where the server reaches a stack's web interface: the
// service's own port when it is on the server's network, and the loopback
// port it is published on otherwise.
func webPort(p *Project, w StackWeb) uint16 {
	if p != nil && p.onHostNetwork(w.Service) {
		return w.Port
	}
	return w.LocalPort
}

// Keys whose lists a service that extends another adds to the other's,
// and the lists among them where an entry for the same path in the
// container replaces the other's.
var (
	extendsAppends = map[string]bool{
		"ports": true, "expose": true, "dns": true, "dns_search": true, "tmpfs": true, "cap_add": true, "cap_drop": true,
		"devices": true, "volumes": true, "secrets": true, "configs": true, "env_file": true, "external_links": true,
		"group_add": true, "extra_hosts": true, "security_opt": true,
	}
	extendsByTarget = map[string]bool{"volumes": true, "devices": true}
	// What a service never takes from the one it extends.
	extendsNotShared = map[string]bool{"depends_on": true, "links": true, "volumes_from": true, "extends": true}
)

// resolveExtends replaces each service that extends another of the same
// file with the two merged, as compose merges them: the extending
// service's values win, mappings merge key by key, and lists add up.
func resolveExtends(services map[string]any) error {
	done := map[string]map[string]any{}
	var resolve func(name string, seen []string) (map[string]any, error)
	resolve = func(name string, seen []string) (map[string]any, error) {
		if r, ok := done[name]; ok {
			return r, nil
		}
		for _, s := range seen {
			if s == name {
				return nil, composeErr("the services %s extend each other in a circle", strings.Join(append(seen, name), ", "))
			}
		}
		raw, ok := services[name].(map[string]any)
		if !ok {
			return nil, composeErr("the service %s must be a mapping", name)
		}
		ext, ok := raw["extends"]
		if !ok {
			done[name] = raw
			return raw, nil
		}
		var base string
		switch t := ext.(type) {
		case string:
			base = t
		case map[string]any:
			if file := scalar(t["file"]); file != "" {
				return nil, composeErr("the service %s extends a service of %s, a file the stack doesn't have; write that service into this file", name, file)
			}
			base = scalar(t["service"])
		}
		if base == "" {
			return nil, composeErr("the service %s extends no service", name)
		}
		if _, ok := services[base]; !ok {
			return nil, composeErr("the service %s extends %s, which the file doesn't have", name, base)
		}
		parent, err := resolve(base, append(seen, name))
		if err != nil {
			return nil, err
		}
		merged := map[string]any{}
		for k, v := range parent {
			if !extendsNotShared[k] {
				merged[k] = v
			}
		}
		for k, v := range raw {
			if k == "extends" {
				continue
			}
			merged[k] = mergeServiceKey(k, merged[k], v)
		}
		done[name] = merged
		return merged, nil
	}
	for _, name := range sortedKeys(services) {
		merged, err := resolve(name, nil)
		if err != nil {
			return err
		}
		services[name] = merged
	}
	return nil
}

// mergeServiceKey merges one key of a service that extends another.
func mergeServiceKey(key string, base, over any) any {
	if base == nil {
		return over
	}
	switch key {
	case "environment", "labels", "sysctls", "annotations":
		b, errB := stringMap(base, true)
		o, errO := stringMap(over, true)
		if errB != nil || errO != nil {
			return over
		}
		out := map[string]any{}
		for k, v := range b {
			out[k] = v
		}
		for k, v := range o {
			out[k] = v
		}
		return out
	}
	if extendsAppends[key] {
		b, okB := base.([]any)
		o, okO := over.([]any)
		if !okB || !okO {
			return over
		}
		if !extendsByTarget[key] {
			return append(append([]any{}, b...), o...)
		}
		replaced := map[string]bool{}
		for _, item := range o {
			replaced[mountTarget(item)] = true
		}
		var out []any
		for _, item := range b {
			if !replaced[mountTarget(item)] {
				out = append(out, item)
			}
		}
		return append(out, o...)
	}
	if b, ok := base.(map[string]any); ok {
		if o, ok := over.(map[string]any); ok {
			out := map[string]any{}
			for k, v := range b {
				out[k] = v
			}
			for k, v := range o {
				out[k] = mergeServiceKey("", out[k], v)
			}
			return out
		}
	}
	return over
}

// mountTarget is the path in the container of a volume or a device, in
// either of compose's ways of writing them.
func mountTarget(item any) string {
	if m, ok := item.(map[string]any); ok {
		return path.Clean(scalar(m["target"]))
	}
	parts := strings.Split(scalar(item), ":")
	if len(parts) == 1 {
		return path.Clean(parts[0])
	}
	return path.Clean(parts[1])
}
