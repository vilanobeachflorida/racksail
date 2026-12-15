package containers

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// Warning is something a compose file or an Unraid template asks for that
// Racksail does differently, or that needs a look: a code the screens
// translate, as containers.warning.<code> in the module's catalog, with its
// parameters, and the English words.
type Warning struct {
	Code    string         `json:"code" doc:"What the warning is about, as a code the screens translate" example:"compose.build"`
	Params  map[string]any `json:"params,omitempty" doc:"The values its message is filled in with, such as the service"`
	Message string         `json:"message" doc:"The warning in English"`
}

// warningMessages are the English words of the warnings, by code. The
// screens' catalog has the same words as containers.warning.<code>, and
// parameters are names, numbers and paths, never words.
var warningMessages = map[string]string{
	"compose.variable_unset":       "The variable {variable} isn't set, so it is empty.",
	"compose.profile":              "{service} is in a profile, so it doesn't run.",
	"compose.build":                "{service}: its build is left out and its image is pulled.",
	"compose.port_unpublished":     "{service}: port {port}/{protocol} is reached only from other containers. Give it a port on the server to publish it.",
	"compose.one_container":        "{service} runs as one container, not {count}.",
	"compose.device_reservations":  "{service}: device reservations are left out. Give GPUs through /dev/dri in devices.",
	"compose.secret_owner":         "{service}: the owner and mode of the secret {name} are left out, so the file keeps its own.",
	"compose.config_owner":         "{service}: the owner and mode of the config {name} are left out, so the file keeps its own.",
	"compose.left_out.named":       "{service}: {key} is left out: containers are named after the stack and the service.",
	"compose.left_out.platform":    "{service}: {key} is left out: images are pulled for the server's own architecture.",
	"compose.left_out.pull":        "{service}: {key} is left out: images are pulled when the stack is created or updated.",
	"compose.left_out.logging":     "{service}: {key} is left out: the engine keeps every container's output the same way.",
	"compose.left_out.cpu":         "{service}: {key} is left out: CPU is limited with cpus.",
	"compose.left_out.memswap":     "{service}: {key} is left out: memory is limited with mem_limit.",
	"compose.left_out.mac":         "{service}: {key} is left out: the engine gives each container its own MAC address.",
	"compose.left_out.ulimits":     "{service}: {key} is left out: the engine's defaults apply.",
	"compose.left_out.oom":         "{service}: {key} is left out: the kernel's defaults apply.",
	"compose.left_out.security":    "{service}: {key} is left out: containers keep the engine's security profile.",
	"compose.left_out.cgroup":      "{service}: {key} is left out: Racksail chooses where containers run.",
	"compose.left_out.userns":      "{service}: {key} is left out: Racksail chooses the user namespaces.",
	"compose.left_out.links":       "{service}: {key} is left out: services reach containers of other stacks through shared networks.",
	"compose.left_out.gpus":        "{service}: {key} is left out: GPUs are given through /dev/dri in devices.",
	"compose.left_out.runtime":     "{service}: {key} is left out: containers run with the engine's own runtime.",
	"compose.left_out.domain":      "{service}: {key} is left out: containers keep the engine's domain.",
	"compose.left_out.storage":     "{service}: {key} is left out: the engine's storage settings apply.",
	"compose.left_out.isolation":   "{service}: {key} is left out: only Linux containers run.",
	"compose.left_out.blkio":       "{service}: {key} is left out: disk use isn't limited per container.",
	"compose.left_out.devices":     "{service}: {key} is left out: devices are given whole in devices.",
	"compose.left_out.annotations": "{service}: {key} is left out: labels carry what containers need to know.",
	"compose.left_out.attach":      "{service}: {key} is left out: output is always kept.",
	"compose.left_out.develop":     "{service}: {key} is left out: it is for development tools.",

	"unraid.privileged":          "The template runs the app privileged, with every privilege of the server. Accept the risk only if the app needs it; root on this server has to allow such apps too.",
	"unraid.host_network":        "The template runs the app on the server's own network. Accept the risk, or give it ports on the bridge instead.",
	"unraid.container_network":   "The template runs the app in the network of the container {container}, which apps here don't, so it gets the bridge instead.",
	"unraid.custom_network":      "The template puts the app on the network {network}. Choose a container network for it, such as one with addresses on the LAN.",
	"unraid.vpn_network":         "The template sends the app's traffic through the Unraid server's WireGuard tunnel {network}, which doesn't come here, so it gets the bridge instead, and its traffic leaves through this server's own connection. To keep it in a tunnel, run it in a stack behind a VPN container.",
	"unraid.tailscale":           "The template joins the app to your tailnet{named, select, yes { as {hostname}} other {}} through Unraid's Tailscale integration, which doesn't come here, so the app is reached like this server's other apps. To keep it on your tailnet, run it in a stack beside a Tailscale container.",
	"unraid.extra_networks":      "The template also joins the app to {count, plural, one {the network} other {the networks}} {networks} on Unraid. An app here joins one network, so check that the apps it shared {count, plural, one {it} other {them}} with still reach it.",
	"unraid.unraid_path":         "{path} mounts {source}, a place on the Unraid server. Map it to a share or a directory of this server.",
	"unraid.bad_port":            "The port {port} of {setting} isn't a port, so it is left out.",
	"unraid.bad_variable":        "The variable {variable} of {setting} isn't a variable's name, so it is left out.",
	"unraid.unknown_setting":     "The setting {setting} of the type {type} is left out.",
	"unraid.post_args":           "Its post arguments can't be read, so they are left out.",
	"unraid.extra_params":        "Its extra parameters can't be read, so they are left out.",
	"unraid.word_left_out":       "{word} in its extra parameters is left out.",
	"unraid.flag_left_out":       "{flag} in its extra parameters is left out.",
	"unraid.flag_value_left_out": "{flag} {value} in its extra parameters is left out.",
	"unraid.restart_unlimited":   "The app restarts on failure without a limit on retries.",
	"unraid.nvidia":              "The template gives the app an NVIDIA GPU with {flag} {value}. GPUs here are Intel and AMD, through /dev/dri.",

	"account.privileged": "An account's apps can't run privileged, so the app doesn't.",
	"account.gpu":        "An account's apps can't use the server's GPU, so the app doesn't.",
	"account.devices":    "An account's apps can't use devices of the server, so the app doesn't.",
	"account.network":    "An account's apps can't use the server's network or one of its own, so the app is on the bridge.",
	"account.mount":      "An account's apps can't mount {path} of the server, so the app doesn't.",
}

// warning makes a warning of its code and parameters, given as names and
// values in turn. Every code the module uses has words, which a test of
// the module's sources checks.
func warning(code string, params ...any) Warning {
	message := warningMessages[code]
	w := Warning{Code: code}
	for i := 0; i+1 < len(params); i += 2 {
		if w.Params == nil {
			w.Params = map[string]any{}
		}
		w.Params[fmt.Sprint(params[i])] = params[i+1]
	}
	w.Message = i18n.Format(message, w.Params)
	return w
}

// sortWarnings orders warnings by what they say, each once.
func sortWarnings(ws []Warning) []Warning {
	slices.SortFunc(ws, func(a, b Warning) int { return cmp.Compare(a.Message, b.Message) })
	return slices.CompactFunc(ws, func(a, b Warning) bool { return a.Message == b.Message && a.Code == b.Code })
}
