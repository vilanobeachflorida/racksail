package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Some modules install a program of their own to do their work, such as
// restic for backups. That an item with a backup in it installs says little
// about restic, so a trial has the module do with its program what people
// have it for. The items made to try a program's release are of the release's
// version (catalog/updates), and the server has to use that very one.

// tool uses the program behind an item, once the server runs this release of
// it. It remembers what it made, so that using it again shows whether another
// release still knows that.
type tool func(ctx context.Context, release string) error

// toolOf returns what makes the tool for the program behind an item, nil when
// the item has none.
func toolOf(it *item) func(*appServer) tool {
	switch {
	case it.brings("backups.policy"):
		return func(a *appServer) tool { return tryBackups(a, trialFolder).use }
	case it.brings("home.mesh"):
		return func(a *appServer) tool { return (&meshTrial{appServer: a}).use }
	case it.brings("cluster.panel_standby"):
		return func(a *appServer) tool { return (&standbyTrial{appServer: a}).use }
	case it.brings("performance.capacity_test"):
		return func(a *appServer) tool { return a.useLoadTest }
	case it.brings("shares.share"):
		return func(a *appServer) tool { return a.useDiscovery }
	// The catalog has models, too, some of which would take hours to answer.
	case it.brings("ai.model") && strings.HasSuffix(it.recipe.ID, "-trial"):
		return func(a *appServer) tool { return a.useModel }
	}
	return nil
}

// until asks again and again until what it asks for is so. Once the time for
// that is up, it says why it wasn't.
func (a *appServer) until(ctx context.Context, ask func(context.Context) error) error {
	var last error
	for {
		err := ask(ctx)
		if err == nil {
			return nil
		}
		// What the deadline cut short says less than the answer before it.
		if last == nil || ctx.Err() == nil {
			last = err
		}
		select {
		case <-ctx.Done():
			return last
		case <-time.After(a.every):
		}
	}
}

// wait asks every now and then how something goes, until it's done or fails.
// What it still does goes into the error once the time for it is up.
func (a *appServer) wait(ctx context.Context, ask func(context.Context) (still string, err error)) error {
	last := ""
	for {
		still, err := ask(ctx)
		// What the deadline cut short says less than the answer before it.
		if err != nil && last != "" && ctx.Err() != nil {
			return fmt.Errorf("%s: %w", last, context.Cause(ctx))
		}
		if err != nil || still == "" {
			return err
		}
		last = still
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", still, context.Cause(ctx))
		case <-time.After(a.every):
		}
	}
}

// only is the one resource that the panel lists at a path: a trial's server
// has no others of the kind.
func only[T any](ctx context.Context, a *appServer, path string) (T, error) {
	var list struct{ Items []T }
	var none T
	if err := a.call(ctx, http.MethodGet, path, nil, &list); err != nil {
		return none, err
	}
	if len(list.Items) != 1 {
		return none, fmt.Errorf("the panel lists %d at %s, not one", len(list.Items), path)
	}
	return list.Items[0], nil
}

// script runs a shell script on a server as root, and returns what it
// printed. Its error says that, too.
func (h *host) script(ctx context.Context, text string, args ...string) (string, error) {
	out, err := h.ssh.Script(ctx, text, args...)
	said := string(bytes.TrimSpace(out))
	if err != nil {
		return said, fmt.Errorf("%w: %s", err, said)
	}
	return said, nil
}

// serviceScript prints the command line of a service's main process.
const serviceScript = `# What a service runs.
pid=$(systemctl show --property=MainPID --value "$1")
if [ "${pid:-0}" = 0 ]; then
	echo "$1 doesn't run"
	exit 1
fi
tr '\0' ' ' <"/proc/$pid/cmdline"
`

// runs waits until a service runs a release of a module's program, from the
// directory that modules install it in.
func (a *appServer) runs(ctx context.Context, service, program, release string) error {
	dir := system.RuntimesDir + "/" + program + "/" + release + "/"
	return a.until(ctx, func(ctx context.Context) error {
		command, err := a.script(ctx, serviceScript, service)
		if err != nil {
			return fmt.Errorf("asking what %s runs: %w", service, err)
		}
		if !strings.Contains(command, dir) {
			return fmt.Errorf("%s runs %s, and nothing of %s", service, command, dir)
		}
		return nil
	})
}

// finish has a resource do something that a job does, and waits for the job.
func (a *appServer) finish(ctx context.Context, path string) error {
	job, err := a.start(ctx, path)
	if err != nil {
		return err
	}
	return a.done(ctx, job)
}

// start has a resource do something that a job does, and returns the job.
func (a *appServer) start(ctx context.Context, path string) (string, error) {
	var started struct{ Job string }
	err := a.act(ctx, path, struct{}{}, &started)
	return started.Job, err
}

// backedUp fails unless the backup a policy just took worked in full. The
// panel shows how it went a moment after the job that took it ends.
func (a *appServer) backedUp(ctx context.Context, policy string) error {
	return a.wait(ctx, func(ctx context.Context) (string, error) {
		var pol struct {
			Status struct {
				Last struct{ Outcome, Message string }
			}
		}
		if err := a.call(ctx, http.MethodGet, "/backups/policies/"+policy, nil, &pol); err != nil {
			return "", err
		}
		switch last := pol.Status.Last; last.Outcome {
		case "succeeded":
			return "", nil
		case "running", "":
			return "its job is done, and the panel doesn't say yet how it went", nil
		default:
			return "", fmt.Errorf("the run was %s: %s", last.Outcome, last.Message)
		}
	})
}

// done waits for a job.
func (a *appServer) done(ctx context.Context, id string) error {
	return a.wait(ctx, func(ctx context.Context) (string, error) {
		var job struct {
			State string
			Error struct{ Message string }
		}
		if err := a.call(ctx, http.MethodGet, "/jobs/"+id, nil, &job); err != nil {
			return "", err
		}
		switch job.State {
		case "succeeded":
			return "", nil
		case "queued", "running":
			return "its job is still " + job.State, nil
		}
		return "", fmt.Errorf("its job %s: %s", job.State, job.Error.Message)
	})
}

// useLoadTest has oha load a site, whose edge must answer every request.
func (a *appServer) useLoadTest(ctx context.Context, release string) error {
	test, err := only[struct{ ID string }](ctx, a, "/performance/capacity-tests")
	if err != nil {
		return err
	}
	var run struct {
		Tool  string
		Steps []struct {
			Concurrency, Requests int
			Statuses, Errors      map[string]int
		}
	}
	if err := a.act(ctx, "/performance/capacity-tests/"+test.ID+"/actions/run", struct{}{}, &run); err != nil {
		return fmt.Errorf("loading the site: %w", err)
	}
	if want := "oha " + release; run.Tool != want {
		return fmt.Errorf("%q loaded the site, not %q", run.Tool, want)
	}
	if len(run.Steps) == 0 {
		return fmt.Errorf("the panel doesn't say how the site did: %+v", run)
	}
	for _, s := range run.Steps {
		// oha ends a step when its time is up and counts the requests still
		// on their way then, one at most for each at a time, as errors.
		others := maps.Clone(s.Errors)
		cut := others[deadlineError]
		delete(others, deadlineError)
		if s.Requests == 0 || s.Statuses["200"] != s.Requests || len(others) > 0 || cut > s.Concurrency {
			return fmt.Errorf("with %d requests at a time, %d were answered, with the statuses %v and the errors %v", s.Concurrency, s.Requests, s.Statuses, s.Errors)
		}
	}
	return nil
}

// deadlineError is how oha counts a request that a step's end cut short.
const deadlineError = "aborted due to deadline"

// useModel has llama.cpp answer with the model: its benchmark first, and then
// the assistant, which tells a model what it is and which tools it may call.
func (a *appServer) useModel(ctx context.Context, release string) error {
	model, err := only[struct{ ID string }](ctx, a, "/ai/models")
	if err != nil {
		return err
	}
	if err := a.until(ctx, func(ctx context.Context) error {
		service, err := only[struct{ Status struct{ Version string } }](ctx, a, "/ai/local-services")
		if err == nil && service.Status.Version != release {
			err = fmt.Errorf("the panel says that the local model service is llama.cpp %q, not %q", service.Status.Version, release)
		}
		return err
	}); err != nil {
		return err
	}
	var speed struct{ TokensPerSecond, PromptPerSecond float64 }
	if err := a.act(ctx, "/ai/models/"+model.ID+"/actions/speed_test", struct{}{}, &speed); err != nil {
		return fmt.Errorf("measuring how fast the model answers: %w", err)
	}
	if speed.TokensPerSecond <= 0 || speed.PromptPerSecond <= 0 {
		return fmt.Errorf("the model reads %.1f tokens a second and writes %.1f", speed.PromptPerSecond, speed.TokensPerSecond)
	}
	if err := a.askModel(ctx); err != nil {
		return fmt.Errorf("asking the assistant something: %w", err)
	}
	return a.runs(ctx, "racksail-ai-llama.service", "llama-cpp", release)
}

// askModel asks the assistant something, and waits until the local model has
// said something, or called a tool.
func (a *appServer) askModel(ctx context.Context) error {
	var talk struct{ ID string }
	if err := a.call(ctx, http.MethodPost, "/ai/conversations", map[string]string{"title": "Trial", "mode": "read-only"}, &talk); err != nil {
		return err
	}
	at := "/ai/conversations/" + talk.ID
	if err := a.call(ctx, http.MethodPost, at+"/messages", map[string]string{"text": "Is this server all right?"}, nil); err != nil {
		return err
	}
	return a.wait(ctx, func(ctx context.Context) (string, error) {
		var now struct {
			Running  bool
			Messages []struct {
				Role, Text, Model string
				ToolCalls         []json.RawMessage
			}
		}
		if err := a.call(ctx, http.MethodGet, at, nil, &now); err != nil {
			return "", err
		}
		for _, m := range now.Messages {
			if m.Role != "assistant" || m.Text == "" && len(m.ToolCalls) == 0 {
				continue
			}
			if !strings.HasPrefix(m.Model, "local/") {
				return "", fmt.Errorf("%q answered, not the local model", m.Model)
			}
			// What it goes on to say is of no interest, and takes time.
			return "", a.call(ctx, http.MethodPost, at+"/stop", struct{}{}, nil)
		}
		if !now.Running {
			return "", fmt.Errorf("the model doesn't answer%s", a.whyNoAnswer(ctx, at))
		}
		return "the model is still at its answer", nil
	})
}

// whyNoAnswer is what the events of a conversation say about an answer that
// failed, for errors.
func (a *appServer) whyNoAnswer(ctx context.Context, conversation string) string {
	events, err := a.send(ctx, http.MethodGet, conversation+"/stream", "application/json", nil)
	if err != nil {
		return ""
	}
	why := ""
	for line := range bytes.Lines(events) {
		var event struct{ Error struct{ Message string } }
		if data, ok := bytes.CutPrefix(line, []byte("data:")); ok && json.Unmarshal(data, &event) == nil && event.Error.Message != "" {
			why = ": " + event.Error.Message
		}
	}
	return why
}

// discoveryScript looks for the server as a Windows computer on its network
// does: it asks everyone there who is a device, and the one that answers what
// it is called.
const discoveryScript = `# Looks for this server on its network.
address=$(ip -4 -oneline route get 10.0.2.2 | sed -n 's/.* src \([0-9.]*\).*/\1/p')
exec python3 -I - "$address" <<'END'
import http.client, socket, sys, uuid
import xml.etree.ElementTree as tree

ADDRESSING = "http://schemas.xmlsoap.org/ws/2004/08/addressing"
DISCOVERY = "http://schemas.xmlsoap.org/ws/2005/04/discovery"
PROFILE = "http://schemas.xmlsoap.org/ws/2006/02/devprof"
ENVELOPE = "http://www.w3.org/2003/05/soap-envelope"
PUBLICATION = "http://schemas.microsoft.com/windows/pub/2005/07"


def message(to, action, body=""):
    return (
        f'<?xml version="1.0" encoding="utf-8"?><soap:Envelope xmlns:soap="{ENVELOPE}" xmlns:wsa="{ADDRESSING}" '
        f'xmlns:wsd="{DISCOVERY}" xmlns:wsdp="{PROFILE}"><soap:Header><wsa:To>{to}</wsa:To><wsa:Action>{action}</wsa:Action>'
        f"<wsa:MessageID>urn:uuid:{uuid.uuid4()}</wsa:MessageID></soap:Header><soap:Body>{body}</soap:Body></soap:Envelope>"
    ).encode()


address = sys.argv[1]
probe = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
probe.settimeout(5)
probe.setsockopt(socket.IPPROTO_IP, socket.IP_MULTICAST_IF, socket.inet_aton(address))
probe.sendto(
    message("urn:schemas-xmlsoap-org:ws:2005:04:discovery", DISCOVERY + "/Probe", "<wsd:Probe><wsd:Types>wsdp:Device</wsd:Types></wsd:Probe>"),
    ("239.255.255.250", 3702),
)
try:
    found = tree.fromstring(probe.recv(65536))
except TimeoutError:
    sys.exit("no device answers on the network")
device = found.findtext(f".//{{{ADDRESSING}}}EndpointReference/{{{ADDRESSING}}}Address").removeprefix("urn:uuid:")
web = http.client.HTTPConnection(address, 5357, timeout=10)
web.request("POST", "/" + device, message("urn:uuid:" + device, "http://schemas.xmlsoap.org/ws/2004/09/transfer/Get"), {"Content-Type": "application/soap+xml"})
name = tree.fromstring(web.getresponse().read()).findtext(f".//{{{PUBLICATION}}}Computer")
want = socket.gethostname().partition(".")[0].upper() + "/Workgroup:WORKGROUP"
if name != want:
    sys.exit(f"the device is called {name}, not {want}")
END
`

// useDiscovery finds the server on its network with wsdd, as Windows does for
// its list of computers.
func (a *appServer) useDiscovery(ctx context.Context, release string) error {
	if err := a.runs(ctx, "racksail-wsdd.service", "wsdd", release); err != nil {
		return err
	}
	// It may have started this moment.
	ctx, cancel := context.WithTimeout(ctx, a.patience)
	defer cancel()
	if err := a.until(ctx, func(ctx context.Context) error {
		_, err := a.script(ctx, discoveryScript)
		return err
	}); err != nil {
		return fmt.Errorf("looking for the server on its network: %w", err)
	}
	return nil
}

// differ names what only one of two lists of lines has, a few of them.
func differ(before, after string) string {
	a, b := strings.Split(before, "\n"), strings.Split(after, "\n")
	var out []string
	for _, side := range []struct {
		sign         string
		these, those []string
	}{{"-", a, b}, {"+", b, a}} {
		for _, line := range side.these {
			if !slices.Contains(side.those, line) {
				out = append(out, side.sign+line)
			}
		}
	}
	return strings.Join(out[:min(len(out), 6)], " / ")
}
