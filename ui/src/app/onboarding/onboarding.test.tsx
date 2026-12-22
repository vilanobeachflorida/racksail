import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Globe } from "lucide-react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Kind } from "@/app/screens/resources/kinds";
import { toast } from "@/design/components/ui/toaster";
import type { Job } from "@/lib/changes";
import { shellMessages } from "@/lib/i18n";
import type { ModuleUI } from "@/modules/types";
import {
  fakeApi,
  fakeLive,
  json,
  renderApp,
  renderShell,
  renderWithProviders,
} from "@/test/render";
import { changeSet } from "@/test/resources";
import { type StepId, splitName, stepIds, suggestModel } from "./api";
import { Outcome } from "./checks";
import onboardingEnglish from "./messages/wizard/en.json";

const webModule: ModuleUI = {
  id: "web",
  name: { id: "web.name" },
  description: { id: "web.description" },
  icon: Globe,
};

function wizard(states: Partial<Record<StepId, string>> = {}, finished = false) {
  return {
    finished,
    steps: stepIds.map((id) => ({ id, state: states[id] ?? "todo" })),
    server: {
      hostname: "web1",
      fqdn: "web1.example.com",
      memoryBytes: 8 * 2 ** 30,
      arch: "amd64",
      modelSize: "medium",
    },
  };
}

const settings = {
  items: [
    {
      id: "netset_1",
      kind: "network.settings",
      revision: 3,
      generation: 3,
      createdAt: "2026-11-16T00:00:00Z",
      updatedAt: "2026-11-16T00:00:00Z",
      scope: { level: "server" },
      spec: { hostname: "web1", domain: "example.com" },
    },
  ],
};

const publicAddresses = {
  local: [{ interface: "eno1", address: "203.0.113.10", public: true }],
  ipv4: "203.0.113.10",
  nat: false,
};

const destinationKind = {
  name: "backups.destination",
  module: "backups",
  title: "Backup destination",
  plural: "destinations",
  description: "Where backups go.",
  prefix: "bkdest",
  scope: "server",
  path: "/api/v1/backups/destinations",
  risks: { create: "medium", update: "medium", delete: "high" },
  actions: [],
  indexes: [],
  events: [],
  backup: { covered: true },
  ui: { titleField: "name" },
  spec: { type: "object", properties: {} },
  status: { type: "object", properties: {} },
  inputs: {},
  outputs: {},
} as unknown as Kind;

/** The wizard at its backups step, with the key kept and no destination yet. */
function backupsStep(create: (request: Request) => Response | Promise<Response>) {
  renderShell({
    modules: [],
    messages: shellMessages,
    api: fakeApi({
      "GET /api/v1/setup": () =>
        json(wizard({ profile: "done", name: "done", network: "done", assistant: "skipped" })),
      "GET /api/v1/backups/destinations": () => json({ items: [] }),
      "GET /api/v1/backups/key": () => json({ exists: true, fingerprint: "7f3a-91c2" }),
      "GET /api/v1/backups/providers": () => json({ providers: [] }),
      "GET /api/v1/kinds": () => json({ kinds: [destinationKind] }),
      "POST /api/v1/backups/destinations": create,
    }),
    path: "/welcome",
    states: { backups: "on" },
  });
}

describe("the setup wizard", () => {
  it("opens the first step to do and checks the server's name as it is typed", async () => {
    const user = userEvent.setup();
    const saved: unknown[] = [];
    const checked: { name?: string }[] = [];
    let state = wizard({ profile: "done" });
    const api = fakeApi({
      "GET /api/v1/setup": () => json(state),
      "PUT /api/v1/setup": async (request) => {
        const body = (await request.json()) as { steps: { id: StepId; state: string }[] };
        saved.push(body);
        state = wizard({ profile: "done", [body.steps[0]?.id ?? "name"]: body.steps[0]?.state });
        return json(state);
      },
      "GET /api/v1/network/settings": () => json(settings),
      "POST /api/v1/setup/checks": async (request) => {
        const body = (await request.json()) as { name?: string; mail?: boolean };
        checked.push(body);
        const name =
          body.name === "web1.example.com"
            ? { name: body.name, state: "here", addresses: ["203.0.113.10"] }
            : { name: body.name, state: "missing" };
        return json({
          addresses: publicAddresses,
          ...(body.name ? { name } : {}),
          checkedAt: "2026-11-16T00:00:00Z",
        });
      },
    });
    renderShell({
      modules: [],
      messages: shellMessages,
      api,
      path: "/welcome",
      states: { web: "on" },
    });
    await screen.findByRole("heading", { level: 1, name: "Set up your server" });
    expect(await screen.findByRole("heading", { name: "Names" })).toBeInTheDocument();
    // The step the wizard opens on leaves focus where the page put it.
    expect(screen.getByRole("heading", { name: "Names" })).not.toHaveFocus();
    const steps = screen.getByRole("navigation", { name: "Setup steps" });
    expect(within(steps).getByRole("button", { name: /^Names/ })).toHaveAttribute(
      "aria-current",
      "step",
    );
    expect(await screen.findByText("web1.example.com points at this server")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Keep this name" })).toBeInTheDocument();

    const field = screen.getByRole("textbox", { name: "Fully qualified name" });
    await user.clear(field);
    await user.type(field, "shop.example.org");
    expect(await screen.findByText("shop.example.org doesn't resolve yet")).toBeInTheDocument();
    expect(
      screen.getByText(/give shop\.example\.org an A record with 203\.0\.113\.10/),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Preview and save" })).toBeEnabled();
    // The name is looked up once it has settled, not at every key.
    expect(checked.filter((c) => c.name?.startsWith("shop.")).map((c) => c.name)).toEqual([
      "shop.example.org",
    ]);

    await user.click(screen.getByRole("button", { name: "Skip this step" }));
    expect(await screen.findByRole("heading", { name: "Network" })).toBeInTheDocument();
    // The next step's title takes focus, as a new page's does.
    expect(screen.getByRole("heading", { name: "Network" })).toHaveFocus();
    expect(saved).toEqual([{ steps: [{ id: "name", state: "skipped" }] }]);
  });

  it("lets a server keep the short name it has", async () => {
    const user = userEvent.setup();
    const api = fakeApi({
      "GET /api/v1/setup": () =>
        json({
          ...wizard({ profile: "done" }),
          server: { hostname: "attic", loginSettable: false },
        }),
    });
    renderShell({
      modules: [],
      messages: shellMessages,
      api,
      path: "/welcome",
      states: { web: "on" },
    });
    const field = await screen.findByRole("textbox", { name: "Fully qualified name" });
    expect(field).toHaveValue("attic");
    const wrong = "Give the host name with its domain, such as server1.example.com.";
    expect(screen.queryByText(wrong)).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Keep this name" })).toBeEnabled();
    // A new name needs its domain.
    await user.type(field, "2");
    expect(await screen.findByText(wrong)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Preview and save" })).toBeDisabled();
  });

  it("lets a server without sites, mail and domains have a short name", async () => {
    const user = userEvent.setup();
    const looked: unknown[] = [];
    const sent: unknown[] = [];
    const api = fakeApi({
      "GET /api/v1/setup": () => json(wizard({ profile: "done" })),
      "GET /api/v1/network/settings": () => json(settings),
      "POST /api/v1/setup/checks": async (request) => {
        looked.push(((await request.json()) as { name?: string }).name);
        return json({ addresses: publicAddresses, checkedAt: "2026-11-16T00:00:00Z" });
      },
      "PUT /api/v1/network/settings/netset_1": async (request) => {
        sent.push(await request.json());
        return json(changeSet({ changes: [], id: "chg_name", title: "Update network settings" }));
      },
    });
    renderShell({
      modules: [],
      messages: shellMessages,
      api,
      path: "/welcome",
      states: { shares: "on" },
    });
    const field = await screen.findByRole("textbox", { name: "Name" });
    const save = () => screen.getByRole("button", { name: "Preview and save" });
    await user.clear(field);
    await user.type(field, "tower.");
    expect(await screen.findByText(/Use letters, digits and dashes, such as tower/)).toBeVisible();
    expect(save()).toBeDisabled();
    await user.type(field, "lan");
    expect(save()).toBeDisabled();
    await user.clear(field);
    await user.type(field, "tower");
    expect(screen.queryByText(/Use letters, digits and dashes/)).not.toBeInTheDocument();
    await waitFor(() => expect(save()).toBeEnabled());
    await user.click(save());
    await screen.findByRole("heading", { name: "Update network settings" });
    expect(sent).toEqual([{ spec: { hostname: "tower", domain: "" }, revision: 3 }]);
    // Only the name with a domain that the server had was looked up.
    expect(looked).toEqual(["web1.example.com"]);
  });

  it("shows what the checks found only for the names in the fields", async () => {
    const user = userEvent.setup();
    // Names whose checks wait until the test lets them answer.
    const held = new Map<string, Promise<void>>();
    const hold = (name: string) => {
      let release = () => {};
      held.set(
        name,
        new Promise((resolve) => {
          release = resolve;
        }),
      );
      return release;
    };
    // The panel gives back each name as it looked it up: lowercase, without its final dot.
    const look = async (typed: string) => {
      const name = typed.trim().toLowerCase().replace(/\.$/, "");
      await held.get(name);
      const here = name === "web1.example.com" || name === "ns1.example.com";
      return here
        ? { name, state: "here", addresses: ["203.0.113.10"] }
        : { name, state: "missing" };
    };
    const api = fakeApi({
      "GET /api/v1/setup": () => json(wizard({ profile: "done" })),
      "GET /api/v1/network/settings": () => json(settings),
      "GET /api/v1/dns/nameservers": () => json({ items: [] }),
      "POST /api/v1/setup/checks": async (request) => {
        const body = (await request.json()) as { name?: string; nameservers?: string[] };
        return json({
          addresses: publicAddresses,
          ...(body.name ? { name: await look(body.name) } : {}),
          nameservers: await Promise.all((body.nameservers ?? []).map(look)),
          checkedAt: "2026-11-16T00:00:00Z",
        });
      },
    });
    renderShell({
      modules: [],
      messages: shellMessages,
      api,
      path: "/welcome",
      states: { dns: "on" },
    });
    const nameChecks = within(await screen.findByRole("region", { name: "The server's name" }));
    const serverChecks = within(await screen.findByRole("region", { name: "Name servers" }));
    expect(
      await nameChecks.findByText("web1.example.com points at this server"),
    ).toBeInTheDocument();
    expect(
      await serverChecks.findByText("ns2.example.com doesn't resolve yet"),
    ).toBeInTheDocument();

    // A name typed since is being checked; what the last name had isn't its.
    const release = hold("shop.example.org");
    const field = screen.getByRole("textbox", { name: "Fully qualified name" });
    await user.clear(field);
    await user.type(field, "Shop.Example.org.");
    expect(nameChecks.queryByText(/web1\.example\.com/)).not.toBeInTheDocument();
    expect(nameChecks.getByText("Checking…")).toBeInTheDocument();
    // The name servers that followed the domain went with it too.
    expect(serverChecks.queryByText(/example\.com/)).not.toBeInTheDocument();
    release();
    expect(await nameChecks.findByText("shop.example.org doesn't resolve yet")).toBeInTheDocument();
    expect(nameChecks.queryByText("Checking…")).not.toBeInTheDocument();

    // A name that can't be looked up has nothing to show.
    await user.clear(field);
    expect(nameChecks.queryByText(/shop\.example\.org/)).not.toBeInTheDocument();
    expect(nameChecks.queryByText("Checking…")).not.toBeInTheDocument();
  });

  it("saves the name, then the name servers that follow its domain, before moving on", async () => {
    const user = userEvent.setup();
    const saved: unknown[] = [];
    const sent: { request: string; body?: unknown }[] = [];
    let state = wizard({ profile: "done" });
    const send = async (request: Request, cs: Parameters<typeof changeSet>[0]) => {
      const url = new URL(request.url);
      sent.push({
        request: `${request.method} ${url.pathname}${url.search}`,
        body: await request.json(),
      });
      return json(changeSet({ changes: [], ...cs }));
    };
    const apply = (request: Request) => {
      sent.push({ request: `${request.method} ${new URL(request.url).pathname}` });
      return json({ ...changeSet({ changes: [] }), dryRun: false, state: "applying" }, 202);
    };
    const api = fakeApi({
      "GET /api/v1/setup": () => json(state),
      "PUT /api/v1/setup": async (request) => {
        const body = (await request.json()) as { steps: { id: StepId; state: string }[] };
        saved.push(body);
        state = wizard({ profile: "done", name: body.steps[0]?.state });
        return json(state);
      },
      "GET /api/v1/network/settings": () => json(settings),
      "GET /api/v1/dns/nameservers": () => json({ items: [] }),
      "POST /api/v1/setup/checks": () =>
        json({ addresses: publicAddresses, checkedAt: "2026-11-16T00:00:00Z" }),
      "PUT /api/v1/network/settings/netset_1": (request) =>
        send(request, { id: "chg_name", title: "Update network settings" }),
      "POST /api/v1/changesets/chg_name/apply": apply,
      "POST /api/v1/dns/nameservers": (request) =>
        send(request, { id: "chg_ns", title: "Create name servers" }),
      "POST /api/v1/changesets/chg_ns/apply": apply,
    });
    renderShell({
      modules: [],
      messages: shellMessages,
      api,
      path: "/welcome",
      states: { dns: "on" },
    });
    const first = await screen.findByRole("textbox", { name: "Name server 1" });
    const second = screen.getByRole("textbox", { name: "Name server 2" });
    await waitFor(() => expect(first).toBeEnabled());
    expect(first).toHaveValue("ns1.example.com");

    const field = screen.getByRole("textbox", { name: "Fully qualified name" });
    await user.clear(field);
    await user.type(field, "shop.example.org");
    // Until they're edited, the name servers follow the domain typed.
    expect(first).toHaveValue("ns1.example.org");
    expect(second).toHaveValue("ns2.example.org");
    await user.clear(second);
    await user.type(second, "ns2.example.net");
    await user.clear(field);
    await user.type(field, "shop.example.net");
    expect(first).toHaveValue("ns1.example.org");

    await user.click(screen.getByRole("button", { name: "Preview and save" }));
    await screen.findByRole("heading", { name: "Update network settings" });
    await user.click(screen.getByRole("button", { name: "Apply" }));
    // The step waits for the name servers' preview, which follows the name's.
    await screen.findByRole("heading", { name: "Create name servers" });
    expect(saved).toEqual([]);
    await user.click(screen.getByRole("button", { name: "Apply" }));
    expect(await screen.findByRole("heading", { name: "Network" })).toBeInTheDocument();
    expect(saved).toEqual([{ steps: [{ id: "name", state: "done" }] }]);
    expect(sent).toEqual([
      {
        request: "PUT /api/v1/network/settings/netset_1?dryRun=true",
        body: { spec: { hostname: "shop", domain: "example.net" }, revision: 3 },
      },
      { request: "POST /api/v1/changesets/chg_name/apply" },
      {
        request: "POST /api/v1/dns/nameservers?dryRun=true",
        body: { spec: { hosts: [{ name: "ns1.example.org" }, { name: "ns2.example.net" }] } },
      },
      { request: "POST /api/v1/changesets/chg_ns/apply" },
    ]);
  });

  it("keeps the name servers saved before until they're changed, and never empties them", async () => {
    const user = userEvent.setup();
    const saved: unknown[] = [];
    const previewed: unknown[] = [];
    let state = wizard({ profile: "done" });
    const nameservers = {
      id: "nsset_1",
      kind: "dns.nameservers",
      revision: 2,
      generation: 2,
      createdAt: "2026-11-16T00:00:00Z",
      updatedAt: "2026-11-16T00:00:00Z",
      scope: { level: "server" },
      spec: {
        contact: "hostmaster@example.com",
        hosts: [
          { name: "ns1.example.com", addresses: ["203.0.113.10"] },
          { name: "ns2.example.com" },
        ],
      },
    };
    const api = fakeApi({
      "GET /api/v1/setup": () => json(state),
      "PUT /api/v1/setup": async (request) => {
        const body = (await request.json()) as { steps: { id: StepId; state: string }[] };
        saved.push(body);
        state = wizard({ profile: "done", name: body.steps[0]?.state });
        return json(state);
      },
      "GET /api/v1/network/settings": () => json(settings),
      "GET /api/v1/dns/nameservers": () => json({ items: [nameservers] }),
      "POST /api/v1/setup/checks": () =>
        json({ addresses: publicAddresses, checkedAt: "2026-11-16T00:00:00Z" }),
      "PUT /api/v1/dns/nameservers/nsset_1": async (request) => {
        previewed.push(await request.json());
        return json(changeSet({ id: "chg_ns", title: "Update name servers", changes: [] }));
      },
    });
    renderShell({
      modules: [],
      messages: shellMessages,
      api,
      path: "/welcome",
      states: { dns: "on" },
    });
    const second = await screen.findByRole("textbox", { name: "Name server 2" });
    await waitFor(() => expect(second).toHaveValue("ns2.example.com"));
    expect(await screen.findByRole("button", { name: "Keep these names" })).toBeEnabled();

    await user.clear(second);
    await user.type(second, "ns2.example.net");
    await user.click(screen.getByRole("button", { name: "Preview and save" }));
    await screen.findByRole("heading", { name: "Update name servers" });
    // A name server that keeps its name keeps its addresses.
    expect(previewed).toEqual([
      {
        spec: {
          contact: "hostmaster@example.com",
          hosts: [
            { name: "ns1.example.com", addresses: ["203.0.113.10"] },
            { name: "ns2.example.net" },
          ],
        },
        revision: 2,
      },
    ]);
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(screen.getByRole("heading", { name: "Names" })).toBeInTheDocument();

    const first = screen.getByRole("textbox", { name: "Name server 1" });
    await user.clear(first);
    await user.clear(second);
    expect(screen.getByText("Give at least one name server.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Preview and save" })).toBeDisabled();
    await user.type(first, "ns1");
    expect(
      screen.getByText("Give the name server's full name, such as ns1.example.com."),
    ).toBeInTheDocument();

    await user.type(first, ".example.com");
    await user.type(second, "ns2.example.com");
    await user.click(screen.getByRole("button", { name: "Keep these names" }));
    expect(await screen.findByRole("heading", { name: "Network" })).toBeInTheDocument();
    expect(saved).toEqual([{ steps: [{ id: "name", state: "done" }] }]);
    expect(previewed).toHaveLength(1);
  });

  it("finishes the profile step when the chosen profile's modules are on already", async () => {
    const user = userEvent.setup();
    const saved: unknown[] = [];
    let state = wizard();
    const api = fakeApi({
      "GET /api/v1/setup": () => json(state),
      "PUT /api/v1/setup": async (request) => {
        const body = (await request.json()) as { steps: { id: StepId; state: string }[] };
        saved.push(body);
        state = wizard({ [body.steps[0]?.id ?? "profile"]: body.steps[0]?.state });
        return json(state);
      },
      "GET /api/v1/modules/profiles": () =>
        json({
          profiles: [
            {
              id: "minimal",
              name: "Minimal",
              description: "Only the network module.",
              modules: ["network"],
            },
          ],
        }),
      "POST /api/v1/modules/profiles/minimal": () =>
        json(
          {
            status: 409,
            title: "Conflict",
            code: "modules.nothing_to_turn_on",
            detail: "Every module of the Minimal profile that can run here is already on.",
            params: { profile: "Minimal" },
          },
          409,
        ),
      "GET /api/v1/network/settings": () => json(settings),
      "POST /api/v1/setup/checks": () =>
        json({ addresses: publicAddresses, checkedAt: "2026-11-16T00:00:00Z" }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/welcome", states: {} });
    await user.click(await screen.findByRole("radio", { name: /^Minimal/ }));
    await user.click(screen.getByRole("button", { name: "Preview and apply" }));
    // There is nothing to preview, and the wizard goes on to the next step.
    expect(await screen.findByRole("heading", { name: "Names" })).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(saved).toEqual([{ steps: [{ id: "profile", state: "done" }] }]);
  });

  /**
   * The wizard at its profile step, offering Web hosting, whose preview
   * applies as the job job_profile, which the test drives through its
   * stream; saved holds what the wizard saved of its steps.
   */
  async function applyWebHosting() {
    const user = userEvent.setup();
    const saved: unknown[] = [];
    let state = wizard();
    const { live, sources } = fakeLive();
    const running: Job = {
      id: "job_profile",
      type: "changeset.apply",
      title: "Turn on the Web hosting profile",
      state: "running",
      progress: { done: 1, total: 4, message: "Installing Caddy" },
      attempt: 1,
      createdAt: "2026-11-16T00:00:00Z",
    };
    const preview = changeSet({ title: "Turn on the Web hosting profile", risk: "low" });
    const api = fakeApi({
      "GET /api/v1/setup": () => json(state),
      "PUT /api/v1/setup": async (request) => {
        const body = (await request.json()) as { steps: { id: StepId; state: string }[] };
        saved.push(body);
        state = wizard({ [body.steps[0]?.id ?? "profile"]: body.steps[0]?.state });
        return json(state);
      },
      "GET /api/v1/modules/profiles": () =>
        json({
          profiles: [
            {
              id: "web-hosting",
              name: "Web hosting",
              description: "Sites with their mail and DNS.",
              modules: ["network", "web"],
            },
          ],
        }),
      "POST /api/v1/modules/profiles/web-hosting": () => json({ skipped: [], changeSet: preview }),
      [`POST /api/v1/changesets/${preview.id}/apply`]: () =>
        json({ ...preview, dryRun: false, state: "applying", job: running.id }, 202),
      "GET /api/v1/jobs/job_profile": () => json(running),
      "GET /api/v1/network/settings": () => json(settings),
      "POST /api/v1/setup/checks": () =>
        json({ addresses: publicAddresses, checkedAt: "2026-11-16T00:00:00Z" }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/welcome", states: {}, live });
    await user.click(await screen.findByRole("radio", { name: /^Web hosting/ }));
    await user.click(screen.getByRole("button", { name: "Preview and apply" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    expect(
      await screen.findByRole("progressbar", { name: "Turning on the profile's modules" }),
    ).toBeInTheDocument();
    // The bar shows as soon as the panel took the change; what the job is
    // doing comes once the job has been read.
    expect(await screen.findByText("Installing Caddy")).toBeInTheDocument();
    const stream = await waitFor(() => {
      const found = sources.find((s) => s.url === "/api/v1/jobs/job_profile/stream");
      expect(found).toBeDefined();
      return found;
    });
    act(() => stream?.open());
    return { saved, running, stream };
  }

  it("goes on from the profile once its modules are on, not once the panel took it", async () => {
    const { saved, running, stream } = await applyWebHosting();
    // The panel took the change, and its job is still turning modules on.
    expect(screen.queryByRole("heading", { name: "Names" })).not.toBeInTheDocument();
    expect(saved).toEqual([]);
    act(() => stream?.emit("job", { ...running, progress: { done: 3, total: 4 } }));
    expect(await screen.findByRole("progressbar")).toHaveAttribute("aria-valuenow", "75");
    act(() =>
      stream?.emit("job", { ...running, state: "succeeded", progress: { done: 4, total: 4 } }),
    );
    expect(await screen.findByRole("heading", { name: "Names" })).toBeInTheDocument();
    expect(saved).toEqual([{ steps: [{ id: "profile", state: "done" }] }]);
  });

  it("stays on the profile, saying why, when its modules weren't all turned on", async () => {
    const { saved, running, stream } = await applyWebHosting();
    act(() =>
      stream?.emit("job", {
        ...running,
        state: "failed",
        error: { code: "core.unavailable", message: "The mirror didn't answer." },
      }),
    );
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("The profile's modules weren't all turned on");
    expect(alert).toHaveTextContent("The mirror didn't answer.");
    expect(screen.getByRole("button", { name: "Preview and apply" })).toBeEnabled();
    expect(screen.queryByRole("heading", { name: "Names" })).not.toBeInTheDocument();
    expect(saved).toEqual([]);
  });

  it("previews a profile with the modules it turns on by name, in the panel's words", async () => {
    const user = userEvent.setup();
    const api = fakeApi({
      "GET /api/v1/setup": () => json(wizard()),
      "GET /api/v1/modules/profiles": () =>
        json({
          profiles: [
            {
              id: "web-hosting",
              name: "Web hosting",
              description: "Sites with their mail and DNS.",
              modules: ["network", "web"],
            },
          ],
        }),
      "POST /api/v1/modules/profiles/web-hosting": () =>
        json({
          skipped: [],
          changeSet: changeSet({
            title: "Turn on the Web hosting profile",
            risk: "low",
            changes: [
              {
                op: "action",
                action: "turn_on",
                kind: "core.module",
                id: "mod_01m8t9hfwgfw5bc1azqcx0xybq",
                scope: { level: "server" },
                source: { type: "request" },
                before: { module: "web", enabled: false },
                after: { module: "web", enabled: true },
                diff: [{ path: "enabled", op: "replace", before: false, after: true }],
              },
            ],
            effects: [{ type: "service", action: "enable", target: "racksail-edge.service" }],
          }),
        }),
    });
    renderShell({
      modules: [webModule],
      messages: { ...shellMessages, "web.name": "Web hosting", "web.description": "Sites." },
      api,
      path: "/welcome",
      states: {},
    });
    await user.click(await screen.findByRole("radio", { name: /^Web hosting/ }));
    await user.click(screen.getByRole("button", { name: "Preview and apply" }));
    const preview = await screen.findByRole("dialog");
    expect(
      await within(preview).findByRole("heading", { name: "Turn on the Web hosting profile" }),
    ).toBeInTheDocument();
    // The module by its name, the action and kind in words, and turning a
    // service on as the words table says it.
    expect(within(preview).getByText("Web hosting")).toBeInTheDocument();
    expect(within(preview).getByText("Module")).toBeInTheDocument();
    expect(within(preview).getAllByText("Turn on")).toHaveLength(2);
    expect(
      within(preview).queryByText(/mod_01m8|core\.module|turn_on|Enable/),
    ).not.toBeInTheDocument();
  });

  it("makes the backup key before it asks where backups go", async () => {
    const api = fakeApi({
      "GET /api/v1/setup": () =>
        json(wizard({ profile: "done", name: "done", network: "done", assistant: "skipped" })),
      "GET /api/v1/backups/destinations": () => json({ items: [] }),
      "GET /api/v1/backups/key": () => json({ exists: false }),
    });
    renderShell({
      modules: [],
      messages: shellMessages,
      api,
      path: "/welcome",
      states: { backups: "on" },
    });
    const key = await screen.findByRole("heading", { name: "The backup key" });
    const destination = screen.getByRole("heading", { name: "Where backups go" });
    expect(
      key.compareDocumentPosition(destination) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(screen.getByRole("button", { name: "Make the backup key" })).toBeInTheDocument();
    // The panel refuses a destination until there is a key, so it isn't asked for yet.
    expect(screen.getByText(/a destination comes once the key is kept/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Preview and add" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Continue" })).toBeDisabled();
  });

  describe("the backup key", () => {
    const shown = {
      ceremony: "cer_1",
      expires: "2026-11-16T00:10:00Z",
      fingerprint: "7f3a-91c2",
      key: "7G2K-QW9D-4M8T-XR3B",
    };
    /** The wizard at its backups step without a key, which a confirmation keeps. */
    function keyStep(confirm: (request: Request) => Response | Promise<Response>) {
      let kept = false;
      renderShell({
        modules: [],
        messages: shellMessages,
        api: fakeApi({
          "GET /api/v1/setup": () =>
            json(wizard({ profile: "done", name: "done", network: "done", assistant: "skipped" })),
          "GET /api/v1/backups/destinations": () => json({ items: [] }),
          "GET /api/v1/backups/key": () =>
            json(kept ? { exists: true, fingerprint: shown.fingerprint } : { exists: false }),
          "POST /api/v1/backups/key/ceremony": () => json(shown),
          "POST /api/v1/backups/key/ceremony/cer_1/confirm": async (request) => {
            const response = await confirm(request);
            kept ||= response.ok && new URL(request.url).searchParams.get("dryRun") !== "true";
            return response;
          },
        }),
        path: "/welcome",
        states: { backups: "on" },
      });
    }
    const refused = (status: number, code: string, detail: string) =>
      json({ type: "about:blank", status, code, detail }, status);

    it("takes focus from step to step, as each takes the place of the button pressed", async () => {
      const user = userEvent.setup();
      keyStep(() => json(changeSet({ id: "chg_key", title: "Keep the backup key" })));
      const begin = await screen.findByRole("button", { name: "Make the backup key" });
      await user.click(begin);
      // The key and the warning that it's shown once are what's read out.
      const key = await screen.findByRole("group", {
        name: "This is the only time the key is shown",
      });
      await waitFor(() => expect(key).toHaveFocus());
      expect(key).toHaveAccessibleDescription(new RegExp(shown.key));
      await user.click(screen.getByRole("button", { name: "I saved it" }));
      // The field is named apart from the section it's in.
      const typed = await screen.findByRole("textbox", { name: "The key you saved" });
      expect(screen.getByRole("heading", { name: "The backup key" })).toBeInTheDocument();
      await waitFor(() => expect(typed).toHaveFocus());
      await user.click(screen.getByRole("button", { name: "Show it again" }));
      await waitFor(() =>
        expect(
          screen.getByRole("group", { name: "This is the only time the key is shown" }),
        ).toHaveFocus(),
      );
      await user.click(screen.getByRole("button", { name: "I saved it" }));
      await user.type(
        await screen.findByRole("textbox", { name: "The key you saved" }),
        shown.key.toLowerCase(),
      );
      await user.click(screen.getByRole("button", { name: "Preview and keep the key" }));
      const preview = await screen.findByRole("dialog");
      await user.click(within(preview).getByRole("button", { name: "Apply" }));
      // What says the key is kept takes the place of the ceremony, and focus.
      const kept = await screen.findByText(/7f3a-91c2/);
      await waitFor(() => expect(kept).toHaveFocus());
    });

    it("says under the field when what was typed isn't the key, and takes focus there", async () => {
      const user = userEvent.setup();
      const toasted = vi.spyOn(toast, "error");
      keyStep(() =>
        refused(
          422,
          "backups.ceremony_mismatch",
          "What you typed isn't the key that was shown. Paste or type it as you saved it.",
        ),
      );
      await user.click(await screen.findByRole("button", { name: "Make the backup key" }));
      await user.click(await screen.findByRole("button", { name: "I saved it" }));
      const typed = await screen.findByRole("textbox", { name: "The key you saved" });
      await user.type(typed, "7G2K-QW9D-4M8T-XR3C");
      const keep = screen.getByRole("button", { name: "Preview and keep the key" });
      await user.click(keep);
      await waitFor(() => expect(typed).toHaveAttribute("aria-invalid", "true"));
      expect(typed).toHaveAccessibleDescription(/What you typed isn't the key that was shown/);
      await waitFor(() => expect(typed).toHaveFocus());
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(toasted).not.toHaveBeenCalled();
      // Typing again takes the reason away until the panel says otherwise.
      await user.type(typed, "x");
      expect(typed).not.toHaveAttribute("aria-invalid");
    });

    it("starts again, saying why, when the key was shown too long ago", async () => {
      const user = userEvent.setup();
      keyStep(() =>
        refused(
          404,
          "backups.ceremony_gone",
          "That key was shown too long ago, or to someone else. Make a new one.",
        ),
      );
      await user.click(await screen.findByRole("button", { name: "Make the backup key" }));
      await user.click(await screen.findByRole("button", { name: "I saved it" }));
      await user.type(await screen.findByRole("textbox", { name: "The key you saved" }), shown.key);
      await user.click(screen.getByRole("button", { name: "Preview and keep the key" }));
      const begin = await screen.findByRole("button", { name: "Make the backup key" });
      expect(screen.getByRole("alert")).toHaveTextContent(/shown too long ago/);
      await waitFor(() => expect(begin).toHaveFocus());
      expect(screen.queryByRole("textbox", { name: "The key you saved" })).not.toBeInTheDocument();
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    });
  });

  it("asks only for what the chosen place needs, and adds storage elsewhere with its secret apart", async () => {
    const user = userEvent.setup();
    const sent: { dryRun: string | null; body: unknown }[] = [];
    backupsStep(async (request) => {
      const dryRun = new URL(request.url).searchParams.get("dryRun");
      sent.push({ dryRun, body: await request.json() });
      return json(changeSet({ id: "chg_dest", title: "Add the destination offsite" }));
    });
    const name = await screen.findByRole("textbox", { name: "Name" });
    // A disk of this server comes first, and only its folder is asked for.
    expect(screen.getByRole("radio", { name: /This server/ })).toBeChecked();
    expect(screen.getByRole("textbox", { name: "Folder" })).toBeInTheDocument();
    for (const other of ["Endpoint", "Bucket", "Server", "User"]) {
      expect(screen.queryByRole("textbox", { name: other })).not.toBeInTheDocument();
    }
    // Sent without a name, it says what needs attention and goes there.
    await user.click(screen.getByRole("button", { name: "Preview and add" }));
    expect(screen.getByText("One field needs attention.")).toBeInTheDocument();
    expect(name).toHaveFocus();
    expect(sent).toEqual([]);
    await user.type(name, "offsite");
    await user.click(screen.getByRole("radio", { name: /S3-compatible storage/ }));
    expect(screen.queryByRole("textbox", { name: "Folder" })).not.toBeInTheDocument();
    expect(screen.queryByRole("textbox", { name: "Server" })).not.toBeInTheDocument();
    await user.type(
      screen.getByRole("textbox", { name: "Endpoint" }),
      "s3.eu-central-003.backblazeb2.com",
    );
    await user.type(screen.getByRole("textbox", { name: "Bucket" }), "acme-backups");
    await user.type(screen.getByRole("textbox", { name: "Access key ID" }), "AKIA4EXAMPLE");
    await user.type(screen.getByLabelText("Secret access key"), "wJalrXUtnFEMI");
    await user.click(screen.getByRole("button", { name: "Preview and add" }));
    const preview = await screen.findByRole("dialog");
    // Only the chosen place's settings go, so the panel takes them.
    const body = {
      spec: {
        name: "offsite",
        type: "s3",
        s3: {
          endpoint: "s3.eu-central-003.backblazeb2.com",
          bucket: "acme-backups",
          accessKeyId: "AKIA4EXAMPLE",
        },
      },
      scope: { level: "server" },
      secrets: { "s3.secretAccessKey": "wJalrXUtnFEMI" },
    };
    expect(sent).toEqual([{ dryRun: "true", body }]);
    // The panel keeps no secret for a preview, so applying sends it again.
    await user.click(within(preview).getByRole("button", { name: "Apply" }));
    await waitFor(() =>
      expect(sent).toEqual([
        { dryRun: "true", body },
        { dryRun: null, body },
      ]),
    );
  });

  it("checks the destination's name in the panel's words before anything is sent", async () => {
    const user = userEvent.setup();
    let sent = false;
    backupsStep(() => {
      sent = true;
      return json(changeSet({ id: "chg_dest", title: "Add the destination" }));
    });
    const name = await screen.findByRole("textbox", { name: "Name" });
    await user.type(name, "My backups");
    await user.type(screen.getByRole("textbox", { name: "Folder" }), "/srv/backups");
    await user.click(screen.getByRole("button", { name: "Preview and add" }));
    expect(await screen.findByText("One field needs attention.")).toBeInTheDocument();
    expect(name).toHaveAccessibleDescription(/This doesn't have the expected format\./);
    expect(name).toHaveFocus();
    expect(sent).toBe(false);
    await user.clear(name);
    await user.type(name, "offsite");
    expect(screen.queryByText("One field needs attention.")).not.toBeInTheDocument();
  });

  it("shows what the panel finds wrong under the field it's about", async () => {
    const user = userEvent.setup();
    const problem = (location: string, reason: string) => ({
      code: "core.bad_value",
      location,
      message: `This value isn't valid: ${reason}.`,
      params: { reason },
    });
    backupsStep(() =>
      json(
        {
          type: "about:blank",
          status: 422,
          code: "core.invalid",
          errors: [
            problem(
              "body.spec.sftp.hostKey",
              "paste one of the server's SSH public keys, such as ssh-ed25519 AAAA...",
            ),
            problem("body.spec.type", "choose where the backups go"),
          ],
        },
        422,
      ),
    );
    await user.type(await screen.findByRole("textbox", { name: "Name" }), "offsite");
    await user.click(screen.getByRole("radio", { name: /SFTP server/ }));
    await user.type(screen.getByRole("textbox", { name: "Server" }), "backup.example.com");
    await user.type(screen.getByRole("textbox", { name: "User" }), "racksail");
    await user.type(screen.getByRole("textbox", { name: "Folder on the server" }), "/backups/web1");
    const hostKey = screen.getByRole("textbox", { name: "The server's key" });
    await user.type(hostKey, "AAAAC3Nza");
    await user.click(screen.getByRole("button", { name: "Preview and add" }));
    await waitFor(() => expect(hostKey).toHaveAttribute("aria-invalid", "true"));
    expect(hostKey).toHaveAccessibleDescription(/paste one of the server's SSH public keys/);
    // What no field shows is said above the fields rather than lost.
    const elsewhere = "This value isn't valid: choose where the backups go.";
    expect(screen.getByText(elsewhere)).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    // Changing the key takes its problem away; the rest stay until they're dealt with.
    await user.type(hostKey, "x");
    expect(hostKey).not.toHaveAttribute("aria-invalid");
    expect(screen.getByText(elsewhere)).toBeInTheDocument();
  });

  it("says what NAT, a blocked port 25 and missing reverse DNS need", async () => {
    const user = userEvent.setup();
    const saved: unknown[] = [];
    const api = fakeApi({
      "GET /api/v1/setup": () => json(wizard({ profile: "done", name: "done" })),
      "PUT /api/v1/setup": async (request) => {
        saved.push(await request.json());
        return json(wizard({ profile: "done", name: "done", network: "done" }));
      },
      "POST /api/v1/setup/checks": () =>
        json({
          addresses: {
            local: [{ interface: "eth0", address: "192.168.1.10", public: false }],
            ipv4: "198.51.100.7",
            nat: true,
            forward: [
              { port: 25, protocol: "tcp", for: "Mail" },
              { port: 443, protocol: "udp", for: "Edge" },
              { port: 8443, protocol: "tcp", for: "The panel" },
            ],
          },
          name: { name: "web1.example.com", state: "here", addresses: ["198.51.100.7"] },
          mail: { target: "gmail-smtp-in.l.google.com:25", open: false, error: "i/o timeout" },
          reverse: [{ address: "198.51.100.7", state: "missing" }],
          checkedAt: "2026-11-16T00:00:00Z",
        }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/welcome", states: {} });
    expect(
      await screen.findByText("The internet sees this server at 198.51.100.7, through NAT"),
    ).toBeInTheDocument();
    expect(screen.getByText(/forward the ports it serves to it/)).toBeInTheDocument();
    const ports = screen.getByRole("list", { name: "Ports to forward" });
    expect(
      within(ports)
        .getAllByRole("listitem")
        .map((li) => li.textContent),
    ).toEqual(["25/tcp: Mail", "443/udp: Edge", "8443/tcp: The panel"]);
    expect(screen.getByText("Mail can't leave the server on port 25")).toBeInTheDocument();
    expect(screen.getByText(/What happened: i\/o timeout/)).toBeInTheDocument();
    expect(screen.getByText("198.51.100.7 has no reverse DNS")).toBeInTheDocument();
    expect(screen.getByText(/set its reverse DNS to web1\.example\.com/)).toBeInTheDocument();
    expect(screen.getByText("web1.example.com points at this server")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Continue" }));
    await waitFor(() => expect(saved).toEqual([{ steps: [{ id: "network", state: "done" }] }]));
    expect(await screen.findByRole("heading", { name: "Assistant" })).toBeInTheDocument();
    // The button that was pressed went with the step; focus didn't.
    expect(screen.getByRole("heading", { name: "Assistant" })).toHaveFocus();
  });

  describe("the assistant step", () => {
    const model = (id: string, memoryMB: number) => ({
      catalog: "official",
      catalogName: "official",
      catalogTitle: "Official",
      id,
      kind: "model",
      name: id,
      summary: `The ${id}.`,
      licenseClass: "Apache-2.0",
      official: true,
      path: `models/${id}`,
      version: "1",
      requires: { memoryMB },
    });
    const provider = (name: string, disabled = false) => ({
      id: `aiprov_${name}`,
      kind: "ai.provider",
      revision: 1,
      generation: 1,
      createdAt: "2026-11-16T00:00:00Z",
      updatedAt: "2026-11-16T00:00:00Z",
      scope: { level: "server" },
      spec: { name, type: "openai", models: ["gpt-4o-mini"], disabled },
    });
    const at = (
      routes: Parameters<typeof fakeApi>[0],
      shell: Partial<Parameters<typeof renderShell>[0]> = {},
    ) => {
      let state = wizard({ profile: "done", name: "done", network: "done" });
      const saved: unknown[] = [];
      const api = fakeApi({
        "GET /api/v1/setup": () => json(state),
        "PUT /api/v1/setup": async (request) => {
          const body = (await request.json()) as { steps: { id: StepId; state: string }[] };
          saved.push(body);
          state = wizard({
            profile: "done",
            name: "done",
            network: "done",
            assistant: body.steps[0]?.state,
          });
          return json(state);
        },
        ...routes,
      });
      renderShell({
        modules: [],
        messages: shellMessages,
        api,
        path: "/welcome",
        states: { ai: "on", marketplace: "on" },
        ...shell,
      });
      return saved;
    };

    it("gives memory in GiB, as the rest of the panel does", async () => {
      at({
        "GET /api/v1/catalog/items": () =>
          json({ items: [model("small", 4096), model("large", 16384)] }),
        "GET /api/v1/ai/providers": () => json({ items: [] }),
      });
      expect(await screen.findByRole("heading", { name: "Assistant" })).toBeInTheDocument();
      expect(
        await screen.findByText(
          "The server has 8 GiB of memory, which suits a medium local model.",
        ),
      ).toBeInTheDocument();
      expect(await screen.findByText("Needs 4 GiB · Apache-2.0")).toBeInTheDocument();
      expect(screen.getByText("Needs 16 GiB, more than the server has")).toBeInTheDocument();
    });

    it("leads to the providers and the catalogs when no catalog offers local models", async () => {
      at({
        "GET /api/v1/catalog/items": () => json({ items: [] }),
        "GET /api/v1/ai/providers": () => json({ items: [] }),
      });
      expect(
        await screen.findByText("No catalog that is on offers local models"),
      ).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Connect a provider" })).toHaveAttribute(
        "href",
        "/ai/providers",
      );
      expect(screen.getByRole("link", { name: "Turn on a catalog" })).toHaveAttribute(
        "href",
        "/marketplace/catalogs",
      );
      expect(screen.queryByRole("button", { name: "Continue" })).not.toBeInTheDocument();
    });

    it("leads to the marketplace while it's off, as only it fetches the catalogs", async () => {
      const user = userEvent.setup();
      const { live, sources } = fakeLive();
      const turnedOn: string[] = [];
      let items: unknown[] = [];
      at(
        {
          "GET /api/v1/catalog/items": () => json({ items }),
          "GET /api/v1/ai/providers": () => json({ items: [] }),
          "POST /api/v1/modules/marketplace/actions/turn_on": (request) => {
            turnedOn.push(new URL(request.url).search);
            return json(changeSet({ title: "Turn on Marketplace", changes: [] }));
          },
        },
        { states: { ai: "on", marketplace: "off" }, live },
      );
      expect(
        await screen.findByText(
          /Local models come from the catalogs, which are only fetched while/,
        ),
      ).toBeInTheDocument();
      expect(
        screen.queryByText("No catalog that is on offers local models"),
      ).not.toBeInTheDocument();
      expect(screen.queryByRole("link", { name: "Turn on a catalog" })).not.toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Connect a provider" })).toHaveAttribute(
        "href",
        "/ai/providers",
      );
      await user.click(screen.getByRole("button", { name: "Preview and turn on the marketplace" }));
      const dialog = await screen.findByRole("dialog");
      expect(within(dialog).getByText("Turn on Marketplace")).toBeInTheDocument();
      expect(turnedOn).toEqual(["?dryRun=true"]);
      await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
      // The models show as soon as a catalog is fetched, without waiting
      // for the step to be opened again.
      const stream = await waitFor(() => {
        const found = sources.find((s) => s.url === "/api/v1/resources/stream");
        expect(found).toBeDefined();
        return found;
      });
      items = [model("small", 4096)];
      act(() => {
        stream?.open();
        stream?.emit("notice", { op: "status", id: "cat_official", kind: "core.catalog" });
      });
      expect(await screen.findByRole("radio", { name: /small/ })).toBeInTheDocument();
    });

    it("goes on without a local model once a provider is connected", async () => {
      const user = userEvent.setup();
      const saved = at({
        "GET /api/v1/catalog/items": () => json({ items: [] }),
        "GET /api/v1/ai/providers": () =>
          json({ items: [provider("openrouter"), provider("spare", true)] }),
      });
      expect(
        await screen.findByText("The assistant answers through openrouter"),
      ).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: "Continue" }));
      expect(await screen.findByRole("heading", { name: "Backups" })).toBeInTheDocument();
      expect(saved).toEqual([{ steps: [{ id: "assistant", state: "done" }] }]);
    });

    it("says when the local models couldn't load, and tries again", async () => {
      const user = userEvent.setup();
      let fail = true;
      at({
        "GET /api/v1/catalog/items": () =>
          fail
            ? json({ code: "internal", message: "The catalogs are unreachable." }, 500)
            : json({ items: [model("small", 4096)] }),
        "GET /api/v1/ai/providers": () => json({ items: [] }),
      });
      expect(await screen.findByText("The local models couldn't load")).toBeInTheDocument();
      expect(
        screen.queryByText("No catalog that is on offers local models"),
      ).not.toBeInTheDocument();
      fail = false;
      await user.click(screen.getByRole("button", { name: "Try again" }));
      expect(await screen.findByRole("radio", { name: /small/ })).toBeInTheDocument();
    });
  });

  it("sends a test through the alert channel before going on", async () => {
    const user = userEvent.setup();
    const saved: unknown[] = [];
    const tested: string[] = [];
    const done = Object.fromEntries(stepIds.slice(0, 5).map((id) => [id, "done"]));
    const api = fakeApi({
      "GET /api/v1/setup": () => json(wizard(done)),
      "PUT /api/v1/setup": async (request) => {
        saved.push(await request.json());
        return json(wizard({ ...done, notifications: "done" }));
      },
      "GET /api/v1/core/notification-channels": () =>
        json({
          items: [
            {
              id: "nch_1",
              kind: "core.notification_channel",
              revision: 1,
              generation: 1,
              createdAt: "2026-11-16T00:00:00Z",
              updatedAt: "2026-11-16T00:00:00Z",
              scope: { level: "server" },
              spec: { name: "Ops", type: "email" },
            },
          ],
        }),
      "POST /api/v1/core/notification-channels/nch_1/actions/test": () => {
        tested.push("nch_1");
        return json({ changes: [{ output: { notification: { state: "sent" } } }] });
      },
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/welcome", states: {} });
    expect(await screen.findByText("Alerts go to Ops.")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Send a test to Ops" }));
    expect(await screen.findByText("The test reached Ops")).toBeInTheDocument();
    expect(tested).toEqual(["nch_1"]);
    await user.click(screen.getByRole("button", { name: "Continue" }));
    await waitFor(() =>
      expect(saved).toEqual([{ steps: [{ id: "notifications", state: "done" }] }]),
    );
    expect(await screen.findByRole("heading", { name: "Get started" })).toBeInTheDocument();
  });

  it("keeps why a test didn't reach a channel on the step, in words to fix it by", async () => {
    const user = userEvent.setup();
    const done = Object.fromEntries(stepIds.slice(0, 5).map((id) => [id, "done"]));
    let fails = true;
    const reason =
      "hooks.example.com doesn't resolve to an address. Check the address in the channel's settings.";
    const api = fakeApi({
      "GET /api/v1/setup": () => json(wizard(done)),
      "GET /api/v1/core/notification-channels": () =>
        json({
          items: [
            {
              id: "nch_1",
              kind: "core.notification_channel",
              revision: 1,
              generation: 1,
              createdAt: "2026-11-16T00:00:00Z",
              updatedAt: "2026-11-16T00:00:00Z",
              scope: { level: "server" },
              spec: { name: "ops-hook", type: "webhook" },
            },
          ],
        }),
      "POST /api/v1/core/notification-channels/nch_1/actions/test": () =>
        json({
          changes: [
            {
              output: {
                notification: fails
                  ? {
                      state: "failed",
                      lastError: reason,
                      lastErrorCode: "notify.unresolved",
                      lastErrorParams: { host: "hooks.example.com", where: "channel" },
                    }
                  : { state: "sent" },
              },
            },
          ],
        }),
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/welcome", states: {} });
    await user.click(await screen.findByRole("button", { name: "Send a test to ops-hook" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("The test didn't reach ops-hook");
    expect(alert).toHaveTextContent(reason);
    // A test that gets through clears it.
    fails = false;
    await user.click(screen.getByRole("button", { name: "Send a test to ops-hook" }));
    expect(await screen.findByText("The test reached ops-hook")).toBeInTheDocument();
    expect(screen.queryByText(reason)).not.toBeInTheDocument();
  });

  it("adds a channel that gets the panel's alerts unless patterns are typed", async () => {
    const user = userEvent.setup();
    const sent: { spec?: { events?: string[] } }[] = [];
    const done = Object.fromEntries(stepIds.slice(0, 5).map((id) => [id, "done"]));
    const api = fakeApi({
      "GET /api/v1/setup": () => json(wizard(done)),
      "GET /api/v1/core/notification-channels": () => json({ items: [] }),
      "GET /api/v1/notifications/types": () =>
        json({
          types: [
            {
              name: "webhook",
              title: "Webhook",
              description: "Posts each notification as JSON to a URL.",
              schema: {
                type: "object",
                required: ["url"],
                properties: { url: { type: "string" } },
              },
            },
          ],
        }),
      "POST /api/v1/core/notification-channels": async (request) => {
        sent.push((await request.json()) as { spec?: { events?: string[] } });
        return json({ error: "stop at the preview" }, 500);
      },
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/welcome", states: {} });
    const events = await screen.findByRole("textbox", { name: "Events" });
    // The field starts empty and says what empty sends, full disks among it.
    expect(events).toHaveValue("");
    expect(events).toHaveAccessibleDescription(
      /when empty, the panel's alerts: .*a disk filling up/,
    );
    await user.type(screen.getByRole("textbox", { name: "Name" }), "Ops");
    await user.click(screen.getByRole("combobox", { name: "Type" }));
    await user.click(await screen.findByRole("option", { name: "Webhook" }));
    await user.type(await screen.findByRole("textbox", { name: /^URL/ }), "https://hooks.example");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    // Without patterns, the server's alerts apply, which it keeps up to date.
    expect(sent[0]?.spec).not.toHaveProperty("events");
    // The preview the panel couldn't make says so until it's closed.
    const failed = await screen.findByRole("dialog", { name: "Preview the change" });
    expect(within(failed).getByRole("alert")).toHaveTextContent("The change couldn't be previewed");
    const [close] = within(failed).getAllByRole("button", { name: "Close" });
    await user.click(close as HTMLElement);
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());

    await user.type(events, "backups.*, *.failed");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]?.spec?.events).toEqual(["backups.*", "*.failed"]);
  });

  it("finishes from its last step and goes home", async () => {
    const user = userEvent.setup();
    const saved: unknown[] = [];
    const done = Object.fromEntries(stepIds.slice(0, -1).map((id) => [id, "done"]));
    const api = fakeApi({
      "GET /api/v1/setup": () => json(wizard(done)),
      "PUT /api/v1/setup": async (request) => {
        saved.push(await request.json());
        return json(wizard(done, true));
      },
    });
    renderShell({
      modules: [],
      messages: shellMessages,
      api,
      path: "/welcome",
      states: { web: "on", migration: "off" },
    });
    expect(await screen.findByRole("heading", { name: "Get started" })).toBeInTheDocument();
    // The step loads apart from the wizard around it.
    await screen.findByRole("button", { name: "Finish setup" });
    // A site belongs to an account, which comes first.
    const choices = screen.getAllByRole("link").map((link) => link.getAttribute("href"));
    expect(choices.indexOf("/accounts?new=1")).toBeLessThan(choices.indexOf("/web/sites/new"));
    expect(await screen.findByRole("link", { name: /Create a site/ })).toHaveAttribute(
      "href",
      "/web/sites/new",
    );
    // Migration is off, so its choice leads to the screen that turns it on.
    expect(screen.getByRole("link", { name: /Start a migration/ })).toHaveAttribute(
      "href",
      "/migration",
    );
    expect(screen.queryByRole("button", { name: "Skip this step" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Finish setup" }));
    expect(await screen.findByRole("heading", { level: 1, name: "Home" })).toBeInTheDocument();
    expect(saved).toEqual([{ finished: true }]);
  });

  it("offers a first step for what each profile turned on", async () => {
    const done = Object.fromEntries(stepIds.slice(0, -1).map((id) => [id, "done"]));
    const api = fakeApi({ "GET /api/v1/setup": () => json(wizard(done)) });
    const titles = [
      "Create a hosting plan",
      "Open an account",
      "Create a site",
      "Add a mail domain",
      "Add a DNS zone",
      "Create a virtual machine",
      "Install an app",
      "Start a migration",
      "Choose modules",
    ];
    const choices = async (states: Record<string, "on" | "off">) => {
      const view = renderShell({
        modules: [],
        messages: shellMessages,
        api,
        path: "/welcome",
        states,
      });
      await screen.findByRole("heading", { name: "Get started" });
      await screen.findByRole("button", { name: "Finish setup" });
      const names = screen.getAllByRole("link").flatMap((link) => {
        const title = titles.find((t) => link.textContent?.startsWith(t));
        return title ? [`${title} ${link.getAttribute("href")}`] : [];
      });
      view.unmount();
      return names;
    };
    // The web hosting profile's: accounts open on a plan, with their
    // hosting, as everywhere else while hosting is on.
    expect(
      await choices({
        web: "on",
        hosting: "on",
        databases: "on",
        dns: "on",
        mail: "on",
        marketplace: "on",
        network: "on",
      }),
    ).toEqual([
      "Create a hosting plan /hosting/plans/new",
      "Open an account /hosting/open",
      "Create a site /web/sites/new",
      "Add a mail domain /mail/domains/new",
      "Add a DNS zone /dns/zones/new",
      "Install an app /marketplace",
      "Start a migration /migration",
    ]);
    // The mail server's profile.
    expect(await choices({ mail: "on", dns: "on", backups: "on", network: "on" })).toEqual([
      "Open an account /accounts?new=1",
      "Add a mail domain /mail/domains/new",
      "Add a DNS zone /dns/zones/new",
      "Start a migration /migration",
    ]);
    // A virtualization host's.
    expect(await choices({ vms: "on", containers: "on", storage: "on", network: "on" })).toEqual([
      "Create a virtual machine /vms/machines/new",
      "Start a migration /migration",
    ]);
    // The minimal profile turns on nothing that adds anything.
    expect(await choices({ network: "on" })).toEqual(["Choose modules /settings/modules"]);
    expect(await choices({ web: "on", migration: "on" })).toContain(
      "Start a migration /migration/new",
    );
  });

  it("says what a migration brings to each kind of server", async () => {
    const done = Object.fromEntries(stepIds.slice(0, -1).map((id) => [id, "done"]));
    const api = fakeApi({ "GET /api/v1/setup": () => json(wizard(done)) });
    for (const [states, help] of [
      [{ web: "on" }, "Move accounts, sites and mail from another panel once Migration is on."],
      [
        { web: "on", shares: "on", migration: "on" },
        "Move accounts, sites and mail from another panel.",
      ],
      [{ shares: "on" }, "Bring shares, apps and VMs over from Unraid once Migration is on."],
      [{ shares: "on", migration: "on" }, "Bring shares, apps and VMs over from Unraid."],
    ] as const) {
      const view = renderShell({
        modules: [],
        messages: shellMessages,
        api,
        path: "/welcome",
        states,
      });
      expect(await screen.findByRole("link", { name: /Start a migration/ })).toHaveTextContent(
        `Start a migration${help}`,
      );
      view.unmount();
    }
  });

  it("is offered on the home screen until it's finished", async () => {
    let finished = false;
    const api = fakeApi({
      "GET /api/v1/setup": () => json(wizard({ profile: "done", name: "skipped" }, finished)),
    });
    const first = renderShell({ modules: [], messages: shellMessages, api, path: "/" });
    expect(await screen.findByRole("heading", { name: "Finish setting up" })).toBeInTheDocument();
    expect(screen.getByText("2 of 7 steps done.")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Continue setup" })).toHaveAttribute(
      "href",
      "/welcome",
    );
    first.unmount();

    finished = true;
    renderShell({ modules: [], messages: shellMessages, api, path: "/" });
    await screen.findByRole("heading", { level: 1, name: "Home" });
    await waitFor(() =>
      expect(screen.queryByRole("heading", { name: "Finish setting up" })).not.toBeInTheDocument(),
    );
  });

  it("isn't offered to people who can't run it", async () => {
    let asked = false;
    const api = fakeApi({
      "GET /api/v1/setup": () => {
        asked = true;
        return json(wizard());
      },
    });
    renderShell({ modules: [], messages: shellMessages, api, path: "/", can: () => false });
    await screen.findByRole("heading", { level: 1, name: "Home" });
    expect(screen.queryByRole("heading", { name: "Finish setting up" })).not.toBeInTheDocument();
    expect(asked).toBe(false);
  });
});

describe("signing in to a new server", () => {
  afterEach(() => window.history.replaceState(null, "", "/"));

  const signingIn = (setup: () => Response) => {
    let signedIn = false;
    return fakeApi({
      "GET /api/v1/health": () => json({ status: "ok", checks: [] }),
      "GET /api/v1/version": () =>
        json({
          version: "1.2.3",
          channel: "stable",
          goVersion: "go1.27",
          os: "linux",
          arch: "arm64",
        }),
      "GET /api/v1/jobs": () => json({ jobs: [] }),
      "GET /api/v1/events": () => json({ events: [] }),
      "GET /api/v1/session": () =>
        signedIn
          ? json({
              user: { id: "user_1", name: "Admin", username: "admin", home: { level: "server" } },
              permissions: ["*"],
              modules: {},
              stepUpMethods: ["password"],
              accounts: [],
            })
          : json({ type: "about:blank", status: 401, code: "core.unauthenticated" }, 401),
      "GET /api/v1/auth/options": () =>
        json({ setupRequired: false, passkeys: false, providers: [] }),
      "POST /api/v1/auth/sign-in": () => {
        signedIn = true;
        return json({ signedIn: true });
      },
      "GET /api/v1/setup": setup,
    });
  };

  const signIn = async () => {
    await userEvent.type(await screen.findByLabelText("Username"), "admin");
    await userEvent.type(screen.getByLabelText("Password"), "correct horse battery");
    await userEvent.click(screen.getByRole("button", { name: "Sign in" }));
  };

  it("opens the setup wizard until someone starts it", async () => {
    renderApp(
      signingIn(() => json(wizard())),
      "/",
      { history: undefined },
    );
    await signIn();
    expect(
      await screen.findByRole("heading", { level: 1, name: "Set up your server" }),
    ).toBeInTheDocument();
    expect(window.location.pathname).toBe("/welcome");
  });

  it("opens the home screen once the wizard is under way", async () => {
    renderApp(
      signingIn(() => json(wizard({ profile: "done" }))),
      "/",
      { history: undefined },
    );
    await signIn();
    expect(await screen.findByRole("heading", { level: 1, name: "Home" })).toBeInTheDocument();
    expect(window.location.pathname).toBe("/");
  });
});

describe("the wizard's helpers", () => {
  it("split a fully qualified name into the host name and its domain", () => {
    expect(splitName(" Web1.Example.com. ")).toEqual({ hostname: "web1", domain: "example.com" });
    expect(splitName("web1")).toEqual({ hostname: "web1", domain: "" });
  });

  it("suggest the largest model that needs at most half the server's memory", () => {
    const models = [
      { id: "tiny", requires: { memoryMB: 1024 } },
      { id: "small", requires: { memoryMB: 4096 } },
      { id: "large", requires: { memoryMB: 6000 } },
    ];
    expect(suggestModel(models, 8 * 2 ** 30)?.id).toBe("small");
    expect(suggestModel(models, 2 * 2 ** 30)?.id).toBe("tiny");
    // None needs half of it, so the smallest that fits at all.
    expect(suggestModel(models, 1.5 * 2 ** 30)?.id).toBe("tiny");
    expect(suggestModel(models, 512 * 2 ** 20)).toBeUndefined();
    expect(suggestModel(models, undefined)).toBeUndefined();
  });

  it("show a placeholder where a check's outcome will be while it runs, not a spinner", () => {
    renderWithProviders(
      <ul>
        <Outcome tone="checking" title="Checking…" />
      </ul>,
      { messages: { ...shellMessages, ...onboardingEnglish } },
    );
    const row = screen.getByRole("listitem");
    expect(row).toHaveAttribute("data-tone", "checking");
    expect(row.querySelector('[data-slot="skeleton"]')).not.toBeNull();
    expect(row.querySelector("svg")).toBeNull();
    expect(row).toHaveTextContent("Checking:");
  });
});
