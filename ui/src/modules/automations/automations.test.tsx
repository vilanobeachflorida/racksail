import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import type { Kind, Resource } from "@/app/screens/resources/kinds";
import type { PanelSession } from "@/lib/api/session";
import { shellMessages } from "@/lib/i18n";
import { fakeApi, json, renderShell, renderWithProviders } from "@/test/render";
import { changeSet } from "@/test/resources";
import ai from "../ai/index";
import aiCatalog from "../ai/messages/en.json";
import type { Overview, Run, RunSummary, StepRecord } from "./api";
import AutomationsCard from "./card";
import automations from "./index";
import catalogEntry from "./messages/en.json";
import catalogRest from "./messages/rest/en.json";
import {
  actionFields,
  cleanSpec,
  mapOf,
  move,
  newStep,
  newTrigger,
  objectOf,
  problemPlace,
  recipient,
  recipientType,
  retype,
  uniqueId,
} from "./model";

const messages = { ...shellMessages, ...catalogEntry, ...catalogRest };

const workflowKind = {
  name: "automations.workflow",
  module: "automations",
  title: "Automation",
  plural: "workflows",
  description: "Workflows for tests.",
  prefix: "auwf",
  scope: "account",
  path: "/api/v1/automations/workflows",
  risks: { create: "medium", update: "medium", delete: "medium" },
  actions: [
    { name: "run", title: "Run now", risk: "medium" },
    { name: "approve", title: "Approve", risk: "medium" },
    { name: "reject", title: "Reject", risk: "low" },
    { name: "cancel", title: "Cancel run", risk: "low" },
  ],
  indexes: [],
  events: [],
  backup: { covered: true },
  ui: { titleField: "name" },
  spec: { type: "object", properties: {} },
  status: { type: "object", properties: {} },
  inputs: {},
  outputs: {},
} as unknown as Kind;

/** Someone signed in, for screens that differ by who is looking. */
const signedIn: PanelSession = {
  user: { id: "user_me", name: "Me", username: "me" },
  permissions: ["*"],
  modules: {},
};

/** Another kind, for the resources a test lists. */
function otherKind(name: string, path: string, prefix: string): Kind {
  const [module, plural] = [name.split(".")[0], path.split("/").pop()];
  return { ...workflowKind, name, module, plural, prefix, path, actions: [] } as unknown as Kind;
}

const deploy = {
  id: "auwf_1",
  kind: "automations.workflow",
  scope: { level: "server" },
  generation: 1,
  revision: 3,
  createdAt: "2026-11-01T10:00:00Z",
  updatedAt: "2026-11-02T10:00:00Z",
  spec: {
    name: "Deploy the shop",
    description: "Staging first, then production once someone agrees.",
    triggers: [
      { id: "nightly", type: "schedule", schedule: "0 2 * * *" },
      { id: "push", type: "webhook", nonce: "abc" },
    ],
    steps: [
      {
        id: "stage",
        type: "action",
        action: { kind: "web.site", op: "action", resource: "web_1", name: "deploy" },
      },
      { id: "ok", type: "approval", approval: { message: "Ship it?" } },
    ],
    identity: { permissions: ["web.site.deploy"] },
  },
  status: {
    phase: "ready",
    next: [{ trigger: "nightly", at: "2026-11-10T07:00:00Z" }],
  },
} as unknown as Resource;

const waiting: RunSummary = {
  id: "aurun_1",
  workflow: "auwf_1",
  workflowName: "Deploy the shop",
  scope: { level: "server" },
  trigger: { type: "manual", by: "developer" },
  state: "waiting",
  step: "ok",
  steps: 2,
  waiting: { reason: "approval", message: "Ship it?" },
  queued: "2026-11-09T10:00:00Z",
};

const run: Run = {
  id: "aurun_1",
  workflow: "auwf_1",
  workflowName: "Deploy the shop",
  scope: { level: "server" },
  generation: 1,
  trigger: { type: "manual", by: "developer" },
  state: "waiting",
  step: 1,
  steps: [
    {
      id: "stage",
      type: "action",
      state: "succeeded",
      changeSet: "chg_stage",
      started: "2026-11-09T10:00:00Z",
      ended: "2026-11-09T10:00:04Z",
      logs: [{ at: "2026-11-09T10:00:00Z", level: "info", message: "Deployed web_1 to staging" }],
    },
    { id: "ok", type: "approval", state: "waiting" },
  ],
  waiting: { reason: "approval", message: "Ship it?", until: "2026-11-10T10:00:00Z" },
  queued: "2026-11-09T10:00:00Z",
  started: "2026-11-09T10:00:00Z",
  spec: deploy.spec as Run["spec"],
};

/** What the overview says, which leaves out what an approval asks. */
function overview(over: Partial<Overview> = {}): Overview {
  return {
    approvals: 1,
    waiting: [{ ...waiting, waiting: { reason: "approval" } }],
    failed: 0,
    last: waiting,
    ...over,
  };
}

function api(extra: Parameters<typeof fakeApi>[0] = {}) {
  return fakeApi({
    "GET /api/v1/kinds": () => json({ kinds: [workflowKind] }),
    "GET /api/v1/automations/workflows": () => json({ items: [deploy] }),
    "GET /api/v1/automations/workflows/auwf_1": () => json(deploy),
    "GET /api/v1/automations/overview": () => json(overview()),
    "GET /api/v1/automations/runs": () => json({ runs: [waiting] }),
    "GET /api/v1/automations/runs/aurun_1": () => json(run),
    "GET /api/v1/catalog/items": () => json({ items: [] }),
    "GET /api/v1/automations/places": () => json({ server: true, scopes: [] }),
    ...extra,
  });
}

describe("the step editor's model", () => {
  it("makes steps and triggers with IDs no other has", () => {
    expect(uniqueId("wait", ["wait", "wait_2"])).toBe("wait_3");
    expect(newStep("wait", ["wait"])).toEqual({
      id: "wait_2",
      type: "wait",
      wait: { duration: "5m" },
    });
    expect(newTrigger("schedule", ["schedule"])).toEqual({
      id: "schedule-2",
      type: "schedule",
      schedule: "0 6 * * *",
    });
  });

  it("changes a step's type, keeping its ID, name and condition", () => {
    const step = {
      id: "check",
      name: "Check",
      if: "inputs.go",
      type: "wait" as const,
      wait: { duration: "1m" },
    };
    expect(retype(step, "notify", ["check"])).toEqual({
      id: "check",
      name: "Check",
      if: "inputs.go",
      type: "notify",
      notify: { title: "", to: [] },
    });
  });

  it("sends only the fields an action step's operation takes", () => {
    const left = {
      kind: "web.site",
      resource: "site_1",
      name: "deploy",
      input: { ref: "main" },
      spec: { name: "shop" },
      scope: " account:acct_1 ",
    };
    expect(actionFields({ ...left, op: "create" })).toEqual({
      kind: "web.site",
      op: "create",
      spec: { name: "shop" },
      scope: "account:acct_1",
    });
    expect(actionFields({ ...left, op: "action" })).toEqual({
      kind: "web.site",
      op: "action",
      resource: "site_1",
      name: "deploy",
      input: { ref: "main" },
    });
    expect(actionFields({ ...left, op: "delete" })).toEqual({
      kind: "web.site",
      op: "delete",
      resource: "site_1",
    });
  });

  it("places the fields a preview refused", () => {
    expect(problemPlace("body.spec.steps[2].notify.title")).toEqual({
      part: "step",
      number: 3,
      field: "notify.title",
    });
    expect(problemPlace("spec.triggers[0]")).toEqual({ part: "trigger", number: 1, field: "" });
    expect(problemPlace("spec.name")).toEqual({ field: "name" });
  });

  it("keeps the type of a recipient just added, before anyone is chosen", () => {
    expect(recipientType(recipient("person", ""))).toBe("person");
    expect(recipientType(recipient("channel", ""))).toBe("channel");
    expect(recipientType(recipient("email", ""))).toBe("email");
    expect(recipientType({ person: "user_ops" })).toBe("person");
  });

  it("moves steps, reads maps and objects, and sends only what each step uses", () => {
    expect(move(["a", "b", "c"], 2, 0)).toEqual(["c", "a", "b"]);
    expect(move(["a", "b"], 0, 5)).toEqual(["a", "b"]);
    expect(mapOf("site = {{ inputs.site }}\n\ncount=2")).toEqual({
      map: { site: "{{ inputs.site }}", count: "2" },
    });
    expect(mapOf("ok = 1\n2 = no")).toEqual({ line: 2 });
    expect(objectOf('{"a": 1}')).toEqual({ a: 1 });
    expect(objectOf("[1]")).toBeUndefined();
    expect(objectOf("")).toEqual({});
    expect(
      cleanSpec({
        name: " Nightly ",
        description: "",
        triggers: [{ id: "manual", type: "manual", events: [] }],
        steps: [
          {
            id: "w",
            type: "wait",
            if: " ",
            wait: { duration: "1m" },
            notify: { title: "left over", to: [] },
            retry: { attempts: 1 },
            set: {},
          },
        ],
        variables: {},
        identity: { permissions: [] },
      }),
    ).toEqual({
      name: "Nightly",
      triggers: [{ id: "manual", type: "manual" }],
      steps: [{ id: "w", type: "wait", wait: { duration: "1m" } }],
    });
  });
});

describe("the automations screens", () => {
  it("ask the assistant to draft a workflow as an automations job", async () => {
    let sent: { text?: string; job?: string } | undefined;
    const at = "2026-11-09T10:00:00Z";
    const conversation = {
      id: "aiconv_1",
      title: "A workflow",
      mode: "ask",
      user: "usr_1",
      created: at,
      updated: at,
      messages: [],
      running: false,
      lastEvent: 0,
    };
    const user = userEvent.setup();
    renderShell({
      modules: [automations, ai],
      messages: { ...messages, ...aiCatalog },
      path: "/automations",
      api: api({
        "GET /api/v1/ai/status": () =>
          json({
            models: [
              { ref: "local", provider: "local", model: "qwen3-4b", local: true, default: true },
            ],
            mode: "ask",
            configured: true,
            usedTokens: 0,
            budget: 0,
            memoryMB: 16384,
            recommended: "medium",
            retentionDays: 90,
          }),
        "GET /api/v1/ai/conversations": () => json({ items: [] }),
        "POST /api/v1/ai/conversations": () => json(conversation),
        "POST /api/v1/ai/conversations/aiconv_1/messages": async (request) => {
          sent = (await request.json()) as typeof sent;
          return json({
            message: { seq: 1, role: "user", created: at, text: sent?.text ?? "" },
            model: "local",
            after: 0,
          });
        },
        "GET /api/v1/ai/conversations/aiconv_1/stream": () =>
          new Response(
            ': connected\n\nid: 1\nevent: update\ndata: {"type":"state","state":"done"}\n\n',
            {
              headers: { "Content-Type": "text/event-stream" },
            },
          ),
        "GET /api/v1/ai/conversations/aiconv_1": () => json(conversation),
      }),
    });
    await user.type(
      await screen.findByRole("textbox", { name: /What should happen, and when/ }),
      "Every night at 2, optimise the shop's database",
    );
    await user.click(screen.getByRole("button", { name: "Draft it" }));
    // The assistant's routing gives drafting workflows a model of its own.
    await waitFor(() => expect(sent).toBeDefined());
    expect(sent?.job).toBe("automations");
    expect(sent?.text).toContain("Every night at 2, optimise the shop's database");
  });

  it("list workflows with what starts them and the runs that wait for someone", async () => {
    renderShell({ modules: [automations], messages, path: "/automations", api: api() });
    expect(await screen.findByText("Deploy the shop")).toBeInTheDocument();
    expect(screen.getByText("On the schedule 0 2 * * *")).toBeInTheDocument();
    expect(screen.getByText("When something posts to its webhook")).toBeInTheDocument();
    expect(await screen.findByText("A run waits for approval")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Deploy the shop, at ok" })).toHaveAttribute(
      "href",
      "/automations/auwf_1/runs/aurun_1",
    );
  });

  it("list workflows at the address the API keeps them at, too", async () => {
    renderShell({ modules: [automations], messages, path: "/automations/workflows", api: api() });
    expect(await screen.findByText("Deploy the shop")).toBeInTheDocument();
    expect(screen.getByText("When something posts to its webhook")).toBeInTheDocument();
  });

  it("say how each workflow last ran, or that it hasn't, once that is known", async () => {
    const nightly = {
      ...deploy,
      id: "auwf_2",
      spec: { ...(deploy.spec as object), name: "Nightly check", description: "Checks." },
    } as unknown as Resource;
    const asked: string[] = [];
    const answer = (next?: string) =>
      api({
        "GET /api/v1/automations/workflows": () => json({ items: [deploy, nightly] }),
        "GET /api/v1/automations/runs": (request) => {
          asked.push(new URL(request.url).search);
          return json({ runs: [waiting], ...(next ? { next } : {}) });
        },
      });
    const first = renderShell({
      modules: [automations],
      messages,
      path: "/automations",
      api: answer(),
    });
    expect(await screen.findByText("Hasn't run yet")).toBeInTheDocument();
    expect(screen.getAllByText(/^Last run /)).toHaveLength(1);
    expect(asked).toContain("?latest=true&limit=200");
    first.unmount();

    // Past the first page, a workflow not on it may have run all the same.
    renderShell({ modules: [automations], messages, path: "/automations", api: answer("more") });
    expect(await screen.findByText(/^Last run /)).toBeInTheDocument();
    expect(screen.getByText("Nightly check")).toBeInTheDocument();
    expect(screen.queryByText("Hasn't run yet")).not.toBeInTheDocument();
  });

  it("count every run that waits for approval, past those it lists", async () => {
    renderShell({
      modules: [automations],
      messages,
      path: "/automations",
      api: api({ "GET /api/v1/automations/overview": () => json(overview({ approvals: 73 })) }),
    });
    expect(await screen.findByText("73 runs wait for approval")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Deploy the shop, at ok" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "72 more wait, among the runs" })).toHaveAttribute(
      "href",
      "/automations/runs",
    );
  });

  it("sum up on the home screen what waits for someone and what failed lately", async () => {
    const card = (body: Overview) => {
      const root = createRootRoute({ component: () => <AutomationsCard /> });
      const router = createRouter({
        routeTree: root,
        history: createMemoryHistory({ initialEntries: ["/"] }),
      });
      return renderWithProviders(<RouterProvider router={router} />, {
        api: api({ "GET /api/v1/automations/overview": () => json(body) }),
        messages,
      });
    };
    const first = card(overview());
    expect(
      await screen.findByRole("link", { name: "Deploy the shop waits for approval" }),
    ).toHaveAttribute("href", "/automations/auwf_1/runs/aurun_1");
    expect(screen.queryByText(/failed in the last day/)).not.toBeInTheDocument();
    first.unmount();

    // The counts are the server's, over every run, not over a page of them.
    const busy = card(overview({ approvals: 120, failed: 7 }));
    expect(
      await screen.findByRole("link", {
        name: "120 runs wait for approval, Deploy the shop among them",
      }),
    ).toHaveAttribute("href", "/automations/auwf_1/runs/aurun_1");
    expect(screen.getByRole("link", { name: "7 runs failed in the last day" })).toHaveAttribute(
      "href",
      "/automations/runs",
    );
    busy.unmount();

    card(
      overview({
        approvals: 0,
        waiting: [],
        last: {
          ...waiting,
          state: "succeeded",
          waiting: undefined,
          queued: new Date().toISOString(),
        },
      }),
    );
    expect(
      await screen.findByText(/^Nothing waits for you\. Deploy the shop last ran/),
    ).toBeInTheDocument();
  });

  it("list every run a page at a time, older ones on request", async () => {
    const user = userEvent.setup();
    const older: RunSummary = {
      ...waiting,
      id: "aurun_0",
      workflowName: "Nightly backup check",
      state: "succeeded",
      waiting: undefined,
    };
    const cursors: string[] = [];
    renderShell({
      modules: [automations],
      messages,
      path: "/automations/runs",
      api: api({
        "GET /api/v1/automations/runs": (request) => {
          const cursor = new URL(request.url).searchParams.get("cursor") ?? "";
          cursors.push(cursor);
          return json(cursor === "" ? { runs: [waiting], next: "page2" } : { runs: [older] });
        },
      }),
    });
    expect(await screen.findByRole("link", { name: "Deploy the shop" })).toBeInTheDocument();
    expect(screen.queryByText("Nightly backup check")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Show older runs" }));
    expect(await screen.findByRole("link", { name: "Nightly backup check" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Show older runs" })).not.toBeInTheDocument();
    expect(cursors).toContain("page2");
  });

  it("make a webhook's new address through a preview and show it once", async () => {
    const calls: string[] = [];
    const user = userEvent.setup();
    const preview = changeSet({ id: "chg_hook", title: "Make a new address" });
    const applied = { ...preview, state: "applied", dryRun: false } as typeof preview;
    renderShell({
      modules: [automations],
      messages,
      path: "/automations/auwf_1",
      api: api({
        "POST /api/v1/automations/workflows/auwf_1/webhooks/push/address": (request) => {
          const dry = new URL(request.url).searchParams.get("dryRun") === "true";
          calls.push(dry ? "preview" : "apply");
          return dry
            ? json({ changeSet: preview, trigger: "push" })
            : json(
                {
                  changeSet: applied,
                  trigger: "push",
                  url: "/api/v1/automations/webhooks/auwf_1/push?signature=new",
                  path: "/api/v1/automations/webhooks/auwf_1/push?signature=new",
                },
                202,
              );
        },
      }),
    });
    expect(await screen.findByText(/It has a signed address/)).toBeInTheDocument();
    expect(screen.queryByDisplayValue(/signature=/)).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Make a new address" }));
    await user.click(await screen.findByRole("button", { name: "Apply" }));
    expect(
      await screen.findByDisplayValue(
        `${window.location.origin}/api/v1/automations/webhooks/auwf_1/push?signature=new`,
      ),
    ).toBeInTheDocument();
    // Applying sends the change again, as only the applied answer has the address.
    expect(calls).toEqual(["preview", "apply"]);
    await user.click(screen.getByRole("button", { name: "Done" }));
    await waitFor(() =>
      expect(screen.queryByDisplayValue(/signature=new/)).not.toBeInTheDocument(),
    );
  });

  it("start a dry run through a preview and link to the run it started", async () => {
    let url = "";
    let body: unknown;
    const user = userEvent.setup();
    const preview = changeSet({ id: "chg_run", title: "Run Deploy the shop" });
    const applied = { ...preview, state: "applied", dryRun: false } as typeof preview;
    renderShell({
      modules: [automations],
      messages,
      path: "/automations/auwf_1",
      api: api({
        "POST /api/v1/automations/workflows/auwf_1/actions/run": async (request) => {
          url = request.url;
          body = await request.json();
          return json(preview);
        },
        "POST /api/v1/changesets/chg_run/apply": () => json(applied),
        "GET /api/v1/changesets/chg_run": () =>
          json({
            ...applied,
            changes: [
              {
                op: "action",
                kind: "automations.workflow",
                id: "auwf_1",
                action: "run",
                scope: { level: "server" },
                source: { type: "request" },
                output: { run: "aurun_9" },
              },
            ],
          }),
      }),
    });
    await user.click(await screen.findByRole("button", { name: "Run now" }));
    await user.click(await screen.findByRole("switch", { name: "Preview only" }));
    await user.click(screen.getByRole("button", { name: "Preview the run" }));
    await waitFor(() => expect(body).toEqual({ inputs: {}, dryRun: true }));
    expect(new URL(url).searchParams.get("dryRun")).toBe("true");
    // Once the action has finished, the dialog links to the run it started.
    await user.click(await screen.findByRole("button", { name: "Apply" }));
    expect(await screen.findByRole("link", { name: "Open the run" })).toHaveAttribute(
      "href",
      "/automations/auwf_1/runs/aurun_9",
    );
  });

  it("show a run's steps and logs, and approve it through a preview", async () => {
    let body: unknown;
    const user = userEvent.setup();
    const decided: Run = {
      ...run,
      steps: [
        {
          ...(run.steps?.[0] as StepRecord),
          logs: [
            {
              at: "2026-11-09T10:00:00Z",
              level: "info",
              message: "Deployed web_1 to staging",
              detail: "3 files changed",
            },
          ],
        },
        {
          id: "check",
          type: "approval",
          state: "succeeded",
          decision: { approved: true, by: "lead", at: "2026-11-09T10:01:00Z", comment: "none" },
        },
        {
          id: "second",
          type: "approval",
          state: "succeeded",
          decision: { approved: false, by: "ops", at: "2026-11-09T10:02:00Z" },
        },
        { id: "ok", type: "approval", state: "waiting" },
      ],
    };
    renderShell({
      modules: [automations],
      messages,
      path: "/automations/auwf_1/runs/aurun_1",
      api: api({
        "GET /api/v1/automations/runs/aurun_1": () => json(decided),
        "POST /api/v1/automations/workflows/auwf_1/actions/approve": async (request) => {
          body = await request.json();
          return json(changeSet({ id: "chg_ok", title: "Approve" }));
        },
      }),
    });
    expect(await screen.findByText("This run waits for a decision")).toBeInTheDocument();
    expect(screen.getByText("Deployed web_1 to staging")).toBeInTheDocument();
    expect(screen.getByText("3 files changed")).toBeInTheDocument();
    // A comment that reads "none" is a comment like any other.
    expect(screen.getByText("Approved by lead: none")).toBeInTheDocument();
    expect(screen.getByText("Rejected by ops")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open its change set" })).toHaveAttribute(
      "href",
      "/changes/chg_stage",
    );
    await user.type(screen.getByRole("textbox", { name: "Comment, kept with the decision" }), "Go");
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(body).toEqual({ run: "aurun_1", comment: "Go" }));
  });

  it("say when a run's results are left out for whoever looks", async () => {
    renderShell({
      modules: [automations],
      messages,
      path: "/automations/auwf_1/runs/aurun_1",
      api: api({ "GET /api/v1/automations/runs/aurun_1": () => json({ ...run, redacted: true }) }),
    });
    expect(await screen.findByText("Some of this run is left out")).toBeInTheDocument();
    expect(screen.getByText("Deployed web_1 to staging")).toBeInTheDocument();
  });

  it("say why a queued run hasn't started", async () => {
    const queued: Run = {
      ...run,
      state: "queued",
      step: 0,
      started: undefined,
      steps: [
        { id: "stage", type: "action", state: "pending" },
        { id: "ok", type: "approval", state: "pending" },
      ],
      waiting: { reason: "turn" },
    };
    renderShell({
      modules: [automations],
      messages,
      path: "/automations/auwf_1/runs/aurun_1",
      api: api({ "GET /api/v1/automations/runs/aurun_1": () => json(queued) }),
    });
    expect(await screen.findByText("Waiting for its turn")).toBeInTheDocument();
    expect(screen.queryByText("This run waits for a decision")).not.toBeInTheDocument();
  });

  it("build a new workflow step by step and preview it before it's added", async () => {
    let body: { spec?: unknown; scope?: unknown } = {};
    const user = userEvent.setup();
    renderShell({
      modules: [automations],
      messages,
      path: "/automations/new",
      api: api({
        "POST /api/v1/automations/workflows": async (request) => {
          body = await request.json();
          return json(changeSet({ id: "chg_new", title: "Add the automation" }));
        },
      }),
    });
    await user.type(await screen.findByRole("textbox", { name: /^Name/ }), "Nightly check");
    await user.click(screen.getByRole("button", { name: "Wait" }));
    await user.click(screen.getByRole("button", { name: "Preview and add" }));
    await waitFor(() =>
      expect(body.spec).toEqual({
        name: "Nightly check",
        triggers: [{ id: "manual", type: "manual" }],
        steps: [{ id: "wait", type: "wait", wait: { duration: "5m" } }],
      }),
    );
    expect(body.scope).toEqual({ level: "server" });
  });

  it("offer only the resellers and accounts someone may add workflows for", async () => {
    let body: { scope?: unknown } = {};
    const user = userEvent.setup();
    renderShell({
      modules: [automations],
      messages,
      path: "/automations/new",
      api: api({
        "GET /api/v1/kinds": () =>
          json({
            kinds: [
              workflowKind,
              otherKind("core.reseller", "/api/v1/resellers", "rsl"),
              otherKind("core.account", "/api/v1/accounts", "acct"),
            ],
          }),
        "GET /api/v1/automations/places": () =>
          json({
            server: false,
            scopes: [
              { level: "account", id: "acct_2" },
              { level: "reseller", id: "rsl_1" },
            ],
          }),
        "GET /api/v1/resellers": () =>
          json({
            items: [{ id: "rsl_1", kind: "core.reseller", spec: { name: "North Hosting" } }],
          }),
        "GET /api/v1/accounts": () =>
          json({
            items: [
              { id: "acct_1", kind: "core.account", spec: { name: "Elsewhere" } },
              { id: "acct_2", kind: "core.account", spec: { name: "Shop" } },
            ],
          }),
        "POST /api/v1/automations/workflows": async (request) => {
          body = await request.json();
          return json(changeSet({ id: "chg_new", title: "Add the automation" }));
        },
      }),
    });
    await user.type(await screen.findByRole("textbox", { name: /^Name/ }), "Nightly check");
    const owner = await screen.findByRole("combobox", { name: /^Belongs to/ });
    // The reseller comes first, so a new workflow belongs to it until someone chooses.
    expect(owner).toHaveTextContent("North Hosting, a reseller");
    await user.click(owner);
    expect(await screen.findByRole("option", { name: "Shop" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "The server" })).not.toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "Elsewhere" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("option", { name: "Shop" }));
    await user.click(screen.getByRole("button", { name: "Wait" }));
    await user.click(screen.getByRole("button", { name: "Preview and add" }));
    await waitFor(() => expect(body.scope).toEqual({ level: "account", id: "acct_2" }));
  });

  it("say so when someone may add workflows nowhere", async () => {
    renderShell({
      modules: [automations],
      messages,
      path: "/automations/new",
      api: api({
        "GET /api/v1/automations/places": () =>
          json(
            {
              type: "about:blank",
              status: 403,
              code: "core.forbidden",
              detail: "You may not do that.",
            },
            403,
          ),
      }),
    });
    expect(await screen.findByText("You may not add workflows anywhere")).toBeInTheDocument();
    expect(screen.queryByRole("combobox", { name: /^Belongs to/ })).not.toBeInTheDocument();
  });

  it("name someone else responsible for a workflow's runs", async () => {
    let body: { spec?: { identity?: unknown } } = {};
    const user = userEvent.setup();
    renderShell({
      modules: [automations],
      messages,
      path: "/automations/new",
      session: signedIn,
      api: api({
        "GET /api/v1/kinds": () =>
          json({ kinds: [workflowKind, otherKind("core.user", "/api/v1/users", "user")] }),
        "GET /api/v1/users": () =>
          json({
            items: [
              { id: "user_me", kind: "core.user", spec: { name: "me" } },
              { id: "user_ops", kind: "core.user", spec: { name: "ops" } },
            ],
          }),
        "POST /api/v1/automations/workflows": async (request) => {
          body = await request.json();
          return json(changeSet({ id: "chg_new", title: "Add the automation" }));
        },
      }),
    });
    await user.type(await screen.findByRole("textbox", { name: /^Name/ }), "Nightly check");
    const responsible = screen.getByRole("combobox", { name: /^Responsible for runs/ });
    expect(responsible).toHaveTextContent("You (me)");
    await user.click(responsible);
    // Whoever is signed in is offered once, as themselves.
    expect(screen.getAllByRole("option", { name: /^me$|^You/ })).toHaveLength(1);
    await user.click(await screen.findByRole("option", { name: "ops" }));
    await user.click(screen.getByRole("button", { name: "Wait" }));
    await user.click(screen.getByRole("button", { name: "Preview and add" }));
    await waitFor(() => expect(body.spec?.identity).toEqual({ owner: "user_ops" }));
  });

  it("choose who may decide and whom to tell by name", async () => {
    let body: {
      spec?: {
        steps?: { approval?: { approvers?: string[] }; notify?: { to?: unknown[] } }[];
      };
    } = {};
    const user = userEvent.setup();
    renderShell({
      modules: [automations],
      messages,
      path: "/automations/new",
      session: signedIn,
      api: api({
        "GET /api/v1/kinds": () =>
          json({
            kinds: [
              workflowKind,
              otherKind("core.user", "/api/v1/users", "user"),
              otherKind("core.notification_channel", "/api/v1/notification-channels", "nch"),
            ],
          }),
        "GET /api/v1/users": () =>
          json({
            items: [
              { id: "user_me", kind: "core.user", spec: { name: "me" } },
              { id: "user_ops", kind: "core.user", spec: { name: "ops" } },
              { id: "user_lead", kind: "core.user", spec: { name: "lead" } },
            ],
          }),
        "GET /api/v1/notification-channels": () =>
          json({
            items: [
              { id: "nch_oncall", kind: "core.notification_channel", spec: { name: "On call" } },
            ],
          }),
        "POST /api/v1/automations/workflows": async (request) => {
          body = await request.json();
          return json(changeSet({ id: "chg_new", title: "Add the automation" }));
        },
      }),
    });
    await user.type(await screen.findByRole("textbox", { name: /^Name/ }), "Release");

    await user.click(screen.getByRole("button", { name: "Approval" }));
    await user.click(await screen.findByRole("combobox", { name: "Add someone who may decide" }));
    await user.click(await screen.findByRole("option", { name: "lead" }));
    // Someone chosen already isn't offered again.
    await user.click(screen.getByRole("combobox", { name: "Add someone who may decide" }));
    expect(screen.queryByRole("option", { name: "lead" })).not.toBeInTheDocument();
    await user.click(await screen.findByRole("option", { name: "ops" }));
    expect(screen.getByRole("combobox", { name: "Approver 2" })).toHaveTextContent("ops");
    await user.click(screen.getByRole("button", { name: "Remove approver 1" }));
    expect(screen.getByRole("combobox", { name: "Approver 1" })).toHaveTextContent("ops");

    await user.click(screen.getByRole("button", { name: "Notify" }));
    await user.type(screen.getByRole("textbox", { name: "Title" }), "Released");
    const [addToStep] = screen.getAllByRole("button", { name: "Add someone" });
    await user.click(addToStep as HTMLElement);
    await user.click(screen.getByRole("combobox", { name: "Send by" }));
    await user.click(await screen.findByRole("option", { name: "Person" }));
    await user.click(screen.getByRole("combobox", { name: "Who" }));
    await user.click(await screen.findByRole("option", { name: "ops" }));
    await user.click(addToStep as HTMLElement);
    await user.click(screen.getAllByRole("combobox", { name: "Send by" })[1] as HTMLElement);
    await user.click(await screen.findByRole("option", { name: "Channel" }));
    await user.click(screen.getAllByRole("combobox", { name: "Who" })[1] as HTMLElement);
    await user.click(await screen.findByRole("option", { name: "On call" }));

    await user.click(screen.getByRole("button", { name: "Preview and add" }));
    await waitFor(() => expect(body.spec?.steps?.[1]?.notify?.to).toBeDefined());
    expect(body.spec?.steps?.[0]?.approval?.approvers).toEqual(["user_ops"]);
    expect(body.spec?.steps?.[1]?.notify?.to).toEqual([
      { person: "user_ops" },
      { channel: "nch_oncall" },
    ]);
  });

  it("take approvers' IDs typed when the people can't be listed", async () => {
    let body: { spec?: { steps?: { approval?: { approvers?: string[] } }[] } } = {};
    const user = userEvent.setup();
    renderShell({
      modules: [automations],
      messages,
      path: "/automations/new",
      session: signedIn,
      api: api({
        "POST /api/v1/automations/workflows": async (request) => {
          body = await request.json();
          return json(changeSet({ id: "chg_new", title: "Add the automation" }));
        },
      }),
    });
    await user.type(await screen.findByRole("textbox", { name: /^Name/ }), "Release");
    await user.click(screen.getByRole("button", { name: "Approval" }));
    await user.type(screen.getByRole("textbox", { name: /^Who may decide/ }), "user_a, user_b");
    expect(screen.getByRole("textbox", { name: /^Who may decide/ })).toHaveValue("user_a, user_b");
    await user.click(screen.getByRole("button", { name: "Preview and add" }));
    await waitFor(() =>
      expect(body.spec?.steps?.[0]?.approval?.approvers).toEqual(["user_a", "user_b"]),
    );
  });

  it("say who is responsible for a workflow's runs", async () => {
    renderShell({
      modules: [automations],
      messages,
      path: "/automations/auwf_1",
      session: signedIn,
      api: api({
        "GET /api/v1/kinds": () =>
          json({ kinds: [workflowKind, otherKind("core.user", "/api/v1/users", "user")] }),
        "GET /api/v1/automations/workflows/auwf_1": () =>
          json({
            ...deploy,
            spec: { ...(deploy.spec as object), identity: { owner: "user_ops" } },
          }),
        "GET /api/v1/users/user_ops": () =>
          json({ id: "user_ops", kind: "core.user", spec: { name: "ops" } }),
      }),
    });
    const fact = await screen.findByText("Responsible for runs");
    await waitFor(() => expect(fact.parentElement).toHaveTextContent("Responsible for runsops"));
  });

  it("offer the resources a run's input names, where the workflow belongs", async () => {
    let body: unknown;
    let listed = "";
    const user = userEvent.setup();
    renderShell({
      modules: [automations],
      messages,
      path: "/automations/auwf_1",
      api: api({
        "GET /api/v1/kinds": () =>
          json({ kinds: [workflowKind, otherKind("web.site", "/api/v1/web/sites", "site")] }),
        "GET /api/v1/automations/workflows/auwf_1": () =>
          json({
            ...deploy,
            scope: { level: "account", id: "acct_1" },
            spec: {
              ...(deploy.spec as object),
              inputs: [
                { name: "site", title: "Site", type: "resource", kind: "web.site", required: true },
              ],
            },
          }),
        "GET /api/v1/web/sites": (request) => {
          listed = new URL(request.url).searchParams.get("scope") ?? "";
          return json({
            items: [
              { id: "site_1", kind: "web.site", spec: { name: "shop" } },
              { id: "site_2", kind: "web.site", spec: { name: "blog" } },
            ],
          });
        },
        "POST /api/v1/automations/workflows/auwf_1/actions/run": async (request) => {
          body = await request.json();
          return json(changeSet({ id: "chg_run", title: "Run Deploy the shop" }));
        },
      }),
    });
    await user.click(await screen.findByRole("button", { name: "Run now" }));
    const dialog = await screen.findByRole("dialog");
    const start = within(dialog).getByRole("button", { name: "Run" });
    expect(start).toBeDisabled();
    await user.click(await within(dialog).findByRole("combobox", { name: /^Site/ }));
    expect(listed).toBe("account:acct_1");
    await user.click(await screen.findByRole("option", { name: "shop" }));
    await user.click(start);
    await waitFor(() => expect(body).toEqual({ inputs: { site: "site_1" }, dryRun: false }));
  });

  it("show the fields a preview refused next to the button that sent it", async () => {
    const user = userEvent.setup();
    renderShell({
      modules: [automations],
      messages,
      path: "/automations/new",
      api: api({
        "POST /api/v1/automations/workflows": () =>
          json(
            {
              type: "about:blank",
              status: 422,
              code: "core.invalid",
              detail: "Some values aren't valid.",
              errors: [
                {
                  location: "spec.steps[0].wait.duration",
                  code: "core.bad_value",
                  message: "Use a duration such as 10m.",
                },
              ],
            },
            422,
          ),
      }),
    });
    await user.type(await screen.findByRole("textbox", { name: /^Name/ }), "Nightly check");
    await user.click(screen.getByRole("button", { name: "Wait" }));
    await user.click(screen.getByRole("button", { name: "Preview and add" }));
    expect(await screen.findByText("The preview found these problems")).toBeInTheDocument();
    expect(screen.getByText(/Use a duration such as 10m\./)).toHaveTextContent(
      "Step 1, wait.duration: Use a duration such as 10m.",
    );
  });
});
