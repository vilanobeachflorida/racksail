import { parse } from "@formatjs/icu-messageformat-parser";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import type { Kind } from "@/app/screens/resources/kinds";
import { shellMessages } from "@/lib/i18n";
import type { CommandContext, InboxItemView, ResourceCommandContext } from "@/modules/types";
import { axeTimeout, axeViolations } from "@/test/axe";
import { fakeApi, json, renderShell } from "@/test/render";
import { changeSet } from "@/test/resources";
import { domainOf, mailboxQuery, postToWebmail, scopeParam } from "./api";
import { lines, makePassword, numberOrUndefined } from "./forms";
import mail from "./index";
import entryWords from "./messages/en.json";
import errorWords from "./messages/errors/en.json";
import restWords from "./messages/rest/en.json";
import mailRest from "./rest";
import screenMessages from "./screens/messages/en.json";

const entry = { ...entryWords, ...restWords };

const at = "2026-10-15T09:00:00Z";
const account = { level: "account", id: "acct_01jq0000000000000000000001" };

/** One of the module's kinds, with what the screens read of it. */
function mailKind(name: string, plural: string, scope: string, actions: string[] = []): Kind {
  return {
    name,
    module: "mail",
    title: plural.slice(0, -1),
    plural,
    description: `Mail ${plural} for tests.`,
    prefix: name.split(".")[1]?.slice(0, 4) ?? "",
    scope,
    path: `/api/v1/mail/${plural.replace(" ", "-")}`,
    risks: { create: "low", update: "medium", delete: "high" },
    actions: actions.map((a) => ({
      name: a,
      title: a,
      summary: a,
      description: a,
      risk: "medium",
      hasInput: true,
    })),
    indexes: [],
    events: [],
    ui: {},
    backup: { covered: true },
    spec: { type: "object", properties: {} },
    status: { type: "object", properties: { phase: { type: "string" } } },
    inputs: {},
    outputs: {},
  } as unknown as Kind;
}

const kinds = [
  mailKind("mail.server", "servers", "server", [
    "flush_queue",
    "hold_messages",
    "release_messages",
    "delete_messages",
    "learn_messages",
  ]),
  mailKind("mail.domain", "domains", "account", ["rotate_dkim"]),
  mailKind("mail.mailbox", "mailboxes", "account", ["suspend", "unsuspend"]),
  mailKind("mail.alias", "aliases", "account"),
];

const domain = {
  id: "mdom_01jq0000000000000000000001",
  kind: "mail.domain",
  scope: account,
  generation: 1,
  revision: 4,
  createdAt: at,
  updatedAt: at,
  spec: { name: "example.com", dmarc: { policy: "quarantine" } },
  status: { phase: "ready", observedGeneration: 1 },
};

const mailbox = {
  id: "mbox_01jq0000000000000000000001",
  kind: "mail.mailbox",
  scope: account,
  generation: 1,
  revision: 2,
  createdAt: at,
  updatedAt: at,
  spec: { address: "jo@example.com", name: "Jo" },
  status: { phase: "ready", usedBytes: 1_048_576, quotaBytes: 1_073_741_824 },
};

const server = {
  id: "mailsrv_01jq0000000000000000000001",
  kind: "mail.server",
  scope: { level: "server" },
  generation: 1,
  revision: 1,
  createdAt: at,
  updatedAt: at,
  spec: { hostname: "mail.example.com" },
  status: { phase: "ready" },
};

const queued = [
  {
    id: "4B1C2D3E5F",
    queue: "deferred",
    sender: "jo@example.com",
    recipients: [
      {
        address: "pat@far.example",
        reason: "connect to far.example[192.0.2.9]:25: Connection timed out",
      },
    ],
    arrived: "2026-10-15T08:00:00Z",
    size: 2048,
  },
  {
    id: "7A8B9C0D1E",
    queue: "hold",
    sender: "",
    recipients: [{ address: "jo@example.com" }],
    arrived: "2026-10-15T08:30:00Z",
    size: 4096,
  },
];

const report = {
  domain: "example.com",
  score: 50,
  address: "192.0.2.10",
  checkedAt: at,
  checks: [
    {
      id: "records",
      title: "DNS records",
      state: "fail",
      // What the server says in English, which the page words itself.
      detail: "The server's own words.",
      code: "records.missing",
      params: { count: "1" },
      fix: "publish_records",
      records: [
        {
          name: "example.com",
          type: "MX",
          value: "10 mail.example.com",
          purpose: "mx",
          managed: true,
          found: true,
        },
        {
          name: "_dmarc.example.com",
          type: "TXT",
          value: "v=DMARC1; p=quarantine",
          purpose: "dmarc",
          found: false,
          answers: ["v=DMARC1; p=none"],
        },
      ],
    },
    {
      id: "dkim",
      title: "DKIM signing",
      state: "pass",
      detail: "Mail is signed, and receivers find the key.",
      code: "dkim.pass",
    },
    {
      id: "port25",
      title: "Outgoing port 25",
      state: "unknown",
      detail: "Port 25 was checked in a way this page doesn't know yet.",
      code: "port25.later",
    },
  ],
};

type Route = (request: Request) => Response | Promise<Response>;
type Sent = { method: string; path: string; search: string; body: unknown };

/** A panel that keeps one mail domain, mailbox and server, recording what it's sent. */
function panel(routes: Record<string, Route> = {}) {
  const sent: Sent[] = [];
  const record =
    (route: Route): Route =>
    async (request) => {
      const url = new URL(request.url);
      const text = request.method === "GET" ? "" : await request.clone().text();
      sent.push({
        method: request.method,
        path: url.pathname,
        search: url.search,
        body: text ? JSON.parse(text) : undefined,
      });
      return route(request);
    };
  const all: Record<string, Route> = {
    "GET /api/v1/kinds": () => json({ kinds }),
    "GET /api/v1/mail/domains": () => json({ items: [domain] }),
    "GET /api/v1/mail/mailboxes": () => json({ items: [mailbox] }),
    "GET /api/v1/mail/aliases": () => json({ items: [] }),
    "GET /api/v1/mail/servers": () => json({ items: [server] }),
    "GET /api/v1/mail/queue": () => json({ messages: queued }),
    "GET /api/v1/core/accounts": () =>
      json({ items: [{ id: account.id, spec: { slug: "jo", name: "Jo's shop" } }] }),
    "GET /api/v1/health": () => json({ status: "ok", checks: [] }),
    "GET /api/v1/version": () =>
      json({ version: "1.2.3", channel: "stable", goVersion: "go1.27.0", os: "linux" }),
    "GET /api/v1/jobs": () => json({ jobs: [] }),
    "GET /api/v1/events": () => json({ events: [] }),
    ...routes,
  };
  const api = fakeApi(
    Object.fromEntries(Object.entries(all).map(([key, route]) => [key, record(route)])),
  );
  return { api, sent };
}

function render(path: string, api = panel().api, can?: (permission: string) => boolean) {
  return renderShell({
    modules: [mail],
    // The errors' words, which other languages load, word problems by their
    // codes rather than as the server said them.
    messages: { ...shellMessages, ...entry, ...errorWords },
    path,
    api,
    ...(can ? { can } : {}),
  });
}

/** A change set as the panel answers once it applies a preview. */
const appliedOf = (preview: ReturnType<typeof changeSet>) => ({
  ...preview,
  state: "applied",
  dryRun: false,
});

describe("the mail overview", () => {
  it("lists the mail domains with what each holds", { timeout: axeTimeout(1) }, async () => {
    render("/mail");
    const table = await screen.findByRole("table", { name: "Mail domains" });
    const link = await within(table).findByRole("link", { name: "example.com" });
    expect(link).toHaveAttribute("href", `/mail/domains/${domain.id}`);
    expect(within(table).getByText("Quarantine what fails")).toBeInTheDocument();
    const row = link.closest('[role="row"]') as HTMLElement;
    await waitFor(() =>
      expect(
        within(row)
          .getAllByRole("cell")
          .map((c) => c.textContent),
      ).toEqual(expect.arrayContaining(["1", "0"])),
    );
    expect(screen.getByRole("link", { name: "Add a mail domain" })).toHaveAttribute(
      "href",
      "/mail/domains/new",
    );
    expect(screen.getByRole("link", { name: /^Mail queue/ })).toHaveAttribute(
      "href",
      "/mail/queue",
    );
    expect(await axeViolations(document.body)).toEqual([]);
  });

  it("says how to start when there are no mail domains", async () => {
    const { api } = panel({ "GET /api/v1/mail/domains": () => json({ items: [] }) });
    render("/mail", api);
    expect(await screen.findByText("No mail domains yet")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Add a mail domain" })).toHaveAttribute(
      "href",
      "/mail/domains/new",
    );
  });

  it("leaves out the queue and adding domains for those who may not", async () => {
    render("/mail", panel().api, (p) => !p.startsWith("mail.server") && p !== "mail.domain.create");
    await screen.findByRole("table", { name: "Mail domains" });
    expect(screen.queryByRole("link", { name: /^Mail queue/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Add a mail domain" })).not.toBeInTheDocument();
  });
});

describe("the mail queue", () => {
  it("holds a message through the change preview", { timeout: axeTimeout(1) }, async () => {
    const user = userEvent.setup();
    const hold = changeSet({ id: "chg_hold", title: "Hold 1 message", risk: "medium" });
    const { api, sent } = panel({
      [`POST /api/v1/mail/servers/${server.id}/actions/hold_messages`]: () => json(hold),
      "POST /api/v1/changesets/chg_hold/apply": () => json(appliedOf(hold)),
      "GET /api/v1/changesets/chg_hold": () => json(appliedOf(hold)),
    });
    render("/mail/queue", api);
    const table = await screen.findByRole("table", { name: "Mail queue" });
    expect(await screen.findByText("2 messages: 1 waiting, 1 held")).toBeInTheDocument();
    expect(await axeViolations(document.body)).toEqual([]);
    expect(
      within(table).getByText("connect to far.example[192.0.2.9]:25: Connection timed out"),
    ).toBeInTheDocument();
    expect(within(table).getByText("A bounce")).toBeInTheDocument();
    await user.click(within(table).getByRole("checkbox", { name: "Select message 4B1C2D3E5F" }));
    const toolbar = screen.getByRole("toolbar", { name: "1 message selected" });
    await user.click(within(toolbar).getByRole("button", { name: "Hold" }));
    const dialog = await screen.findByRole("dialog", { name: "Hold 1 message" });
    const preview = sent.find((s) => s.path.endsWith("/actions/hold_messages"));
    expect(preview?.search).toBe("?dryRun=true");
    expect(preview?.body).toEqual({ ids: ["4B1C2D3E5F"] });
    await user.click(await within(dialog).findByRole("button", { name: "Apply" }));
    await waitFor(() =>
      expect(sent.some((s) => s.path === "/api/v1/changesets/chg_hold/apply")).toBe(true),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });

  it("shows only the held messages when asked", async () => {
    const user = userEvent.setup();
    render("/mail/queue");
    const table = await screen.findByRole("table", { name: "Mail queue" });
    await user.click(screen.getByRole("combobox", { name: "Show" }));
    await user.click(await screen.findByRole("option", { name: "Held" }));
    await waitFor(() =>
      expect(
        within(table).queryByRole("checkbox", { name: "Select message 4B1C2D3E5F" }),
      ).toBeNull(),
    );
    expect(
      within(table).getByRole("checkbox", { name: "Select message 7A8B9C0D1E" }),
    ).toBeInTheDocument();
  });
});

describe("a new mailbox", () => {
  it("asks for a password before anything is sent", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel();
    render("/mail/mailboxes/new", api);
    await user.type(await screen.findByRole("textbox", { name: /^Address/ }), "pat");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(await screen.findByText("Choose a password, or make one up.")).toBeInTheDocument();
    expect(sent.some((s) => s.method === "POST")).toBe(false);
  });

  it("sends the password as a secret, and shows the panel's problem under its field", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/mail/mailboxes": () =>
        json(
          {
            type: "about:blank",
            status: 422,
            code: "validation.failed",
            errors: [
              {
                location: "body.spec.address",
                code: "mail.address_taken",
                params: { value: "pat@example.com" },
                message: "The server's own words.",
              },
              {
                location: "body.spec.quotaMB",
                code: "mail.some_later_problem",
                message: "The quota is too large for this plan.",
              },
            ],
          },
          422,
        ),
    });
    render("/mail/mailboxes/new", api);
    await user.type(await screen.findByRole("textbox", { name: /^Address/ }), "Pat");
    await user.type(screen.getByLabelText(/^Password/), "correct-horse-battery");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    // Problems are worded by their codes, or as the server said them.
    expect(
      await screen.findByText("pat@example.com is already a mailbox or an alias."),
    ).toBeInTheDocument();
    expect(screen.getByText("The quota is too large for this plan.")).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    const create = sent.find((s) => s.method === "POST" && s.path === "/api/v1/mail/mailboxes");
    expect(create?.search).toBe("?dryRun=true");
    expect(create?.body).toEqual({
      spec: { address: "pat@example.com" },
      scope: account,
      secrets: { password: "correct-horse-battery" },
    });
  });
});

describe("a new mailbox's Advanced settings", () => {
  it("open by themselves when the panel's problems are with them", async () => {
    const user = userEvent.setup();
    const { api } = panel({
      "POST /api/v1/mail/mailboxes": () =>
        json(
          {
            type: "about:blank",
            status: 422,
            code: "validation.failed",
            errors: [
              {
                location: "body.spec.sendPerHour",
                code: "mail.some_later_problem",
                message: "This plan sends at most 100 an hour.",
              },
            ],
          },
          422,
        ),
    });
    render("/mail/mailboxes/new", api);
    await user.type(await screen.findByRole("textbox", { name: /^Address/ }), "pat");
    await user.type(screen.getByLabelText(/^Password/), "correct-horse-battery");
    expect(screen.queryByRole("textbox", { name: /^Messages it may send/ })).toBeNull();
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(await screen.findByText("This plan sends at most 100 an hour.")).toBeInTheDocument();
    const perHour = screen.getByRole("textbox", { name: /^Messages it may send/ });
    expect(perHour).toHaveAttribute("aria-invalid", "true");
    await waitFor(() => expect(perHour).toHaveFocus());
    expect(screen.getByText("One field needs attention.")).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("count a problem with one of the addresses it forwards to, and go there", async () => {
    const user = userEvent.setup();
    const { api } = panel({
      "POST /api/v1/mail/mailboxes": () =>
        json(
          {
            type: "about:blank",
            status: 422,
            code: "validation.failed",
            errors: [
              {
                location: "body.spec.forwardTo[0]",
                code: "mail.some_later_problem",
                message: "Mail can't be forwarded to itself.",
              },
            ],
          },
          422,
        ),
    });
    render("/mail/mailboxes/new", api);
    await user.type(await screen.findByRole("textbox", { name: /^Address/ }), "pat");
    await user.type(screen.getByLabelText(/^Password/), "correct-horse-battery");
    await user.click(screen.getByRole("button", { name: "Advanced" }));
    await user.type(screen.getByRole("textbox", { name: "Address 1" }), "pat@example.com");
    await user.click(screen.getByRole("button", { name: "Advanced" }));
    expect(screen.queryByRole("textbox", { name: "Address 1" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(await screen.findByText("Mail can't be forwarded to itself.")).toBeInTheDocument();
    const first = screen.getByRole("textbox", { name: "Address 1" });
    expect(first).toHaveAttribute("aria-invalid", "true");
    await waitFor(() => expect(first).toHaveFocus());
    expect(screen.getByText("One field needs attention.")).toBeInTheDocument();
  });
});

describe("adding a mail domain", () => {
  it("opens its Advanced settings when the panel's problems are with them", async () => {
    const user = userEvent.setup();
    const { api } = panel({
      "POST /api/v1/mail/domains": () =>
        json(
          {
            type: "about:blank",
            status: 422,
            code: "validation.failed",
            errors: [
              {
                location: "body.spec.defaultQuotaMB",
                code: "mail.some_later_problem",
                message: "The plan's mailboxes hold at most 2048 MB.",
              },
              {
                location: "body.spec.dmarc.reportsTo[1]",
                code: "mail.some_later_problem",
                message: "Reports go to an address, such as dmarc@example.com.",
              },
            ],
          },
          422,
        ),
    });
    render("/mail/domains/new", api);
    await user.type(await screen.findByRole("textbox", { name: /^Domain/ }), "example.org");
    expect(screen.queryByRole("textbox", { name: /^Default quota/ })).toBeNull();
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(
      await screen.findByText("The plan's mailboxes hold at most 2048 MB."),
    ).toBeInTheDocument();
    expect(
      screen.getByText("Reports go to an address, such as dmarc@example.com."),
    ).toBeInTheDocument();
    const quota = screen.getByRole("textbox", { name: /^Default quota/ });
    expect(quota).toHaveAttribute("aria-invalid", "true");
    await waitFor(() => expect(quota).toHaveFocus());
    expect(screen.getByText("2 fields need attention.")).toBeInTheDocument();
  });

  it("leads to opening an account first, while there's none", async () => {
    const { api } = panel({ "GET /api/v1/core/accounts": () => json({ items: [] }) });
    // With hosting on, an account opens on a plan, with its hosting.
    for (const [states, href] of [
      [{ mail: "on" }, "/accounts?new=1"],
      [{ mail: "on", hosting: "on" }, "/hosting/open"],
    ] as const) {
      const view = renderShell({
        modules: [mail],
        messages: { ...shellMessages, ...entry, ...errorWords },
        path: "/mail/domains/new",
        api,
        states,
      });
      expect(
        await screen.findByRole("heading", { level: 2, name: "Open an account first" }),
      ).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Open an account" })).toHaveAttribute("href", href);
      expect(screen.queryByRole("button", { name: "Preview the change" })).not.toBeInTheDocument();
      view.unmount();
    }
  });

  it("asks for the account in its own words, and takes focus to the server's reasons", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "GET /api/v1/core/accounts": () =>
        json({
          items: [
            { id: account.id, spec: { slug: "jo", name: "Jo's shop" } },
            { id: "acct_01k70000000000000000000009", spec: { slug: "al", name: "Al's" } },
          ],
        }),
      "POST /api/v1/mail/domains": () =>
        json(
          {
            type: "about:blank",
            status: 422,
            code: "validation.failed",
            errors: [
              {
                location: "body.spec.name",
                code: "mail.some_later_problem",
                message: "example.org is another account's domain.",
              },
            ],
          },
          422,
        ),
    });
    render("/mail/domains/new", api);
    await user.type(await screen.findByRole("textbox", { name: /^Domain/ }), "example.org");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(
      await screen.findByText("Choose the account the domain belongs to."),
    ).toBeInTheDocument();
    expect(screen.getByText("One field needs attention.")).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: /^Account/ })).toHaveFocus();
    expect(sent.some((s) => s.method === "POST")).toBe(false);

    await user.click(screen.getByRole("combobox", { name: /^Account/ }));
    await user.click(await screen.findByRole("option", { name: "Jo's shop (jo)" }));
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    const name = screen.getByRole("textbox", { name: /^Domain/ });
    expect(await screen.findByText("example.org is another account's domain.")).toBeInTheDocument();
    expect(name).toHaveAttribute("aria-invalid", "true");
    await waitFor(() => expect(name).toHaveFocus());
    const create = sent.find((s) => s.method === "POST" && s.path === "/api/v1/mail/domains");
    expect(create?.body).toMatchObject({ scope: { level: "account", id: account.id } });
  });
});

describe("a mail domain", () => {
  it("says where its mail leaves from once the address it names is another account's", async () => {
    const moved = {
      ...domain,
      spec: { ...domain.spec, outboundAddress: "203.0.113.31" },
      status: { ...domain.status, outbound: "203.0.113.25", outboundElsewhere: true },
    };
    const { api } = panel({ [`GET /api/v1/mail/domains/${domain.id}`]: () => json(moved) });
    render(`/mail/domains/${domain.id}`, api);
    expect(await screen.findByText("203.0.113.25")).toBeInTheDocument();
    expect(
      screen.getByText(
        "The domain names 203.0.113.31, which carries another account's mail now, so its mail leaves from this address instead.",
      ),
    ).toBeInTheDocument();
  });

  it("names the default route's address when no other is left", async () => {
    const moved = {
      ...domain,
      spec: { ...domain.spec, outboundAddress: "203.0.113.31" },
      status: { ...domain.status, outboundElsewhere: true },
    };
    const { api } = panel({ [`GET /api/v1/mail/domains/${domain.id}`]: () => json(moved) });
    render(`/mail/domains/${domain.id}`, api);
    expect(
      await screen.findByText("The address of the server's default route"),
    ).toBeInTheDocument();
  });
});

describe("the deliverability checklist", () => {
  it("shows each check and makes its fix through the preview", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    const publish = changeSet({ id: "chg_publish", title: "Publish the records", risk: "low" });
    const { api, sent } = panel({
      [`GET /api/v1/mail/domains/${domain.id}/deliverability`]: () => json(report),
      [`POST /api/v1/mail/domains/${domain.id}/deliverability/fix`]: () => json(publish),
    });
    render("/mail/deliverability", api);
    expect(await screen.findByText("50% of the checks pass")).toBeInTheDocument();
    expect(screen.getByText("Mail leaves from 192.0.2.10.", { exact: false })).toBeInTheDocument();
    // Each check is worded from the catalog, with its values, or as the
    // server said it when the catalog has no words for it.
    expect(
      screen.getByText(
        "1 of the records isn't there yet. Make them where the domain's DNS is hosted, as listed.",
      ),
    ).toBeInTheDocument();
    expect(screen.queryByText("The server's own words.")).not.toBeInTheDocument();
    expect(screen.getByText("Mail is signed, and receivers find the key.")).toBeInTheDocument();
    expect(
      screen.getByText("Port 25 was checked in a way this page doesn't know yet."),
    ).toBeInTheDocument();
    const records = screen.getByRole("table", { name: "DNS records" });
    expect(within(records).getByText("Answers: v=DMARC1; p=none")).toBeInTheDocument();
    expect(within(records).getByText("At your DNS host")).toBeInTheDocument();
    expect(within(records).getByText("Here")).toBeInTheDocument();
    expect(await axeViolations(document.body)).toEqual([]);
    await user.click(screen.getByRole("button", { name: "Publish the records" }));
    await screen.findByRole("dialog", { name: "Publish the records" });
    const fix = sent.find((s) => s.path.endsWith("/deliverability/fix"));
    expect(fix?.search).toBe("?dryRun=true");
    expect(fix?.body).toEqual({ fix: "publish_records" });
  });

  it("offers no fixes to those who may not change the domain", async () => {
    const { api } = panel({
      [`GET /api/v1/mail/domains/${domain.id}/deliverability`]: () => json(report),
    });
    render("/mail/deliverability", api, (p) => p !== "mail.domain.update");
    expect(await screen.findByText("50% of the checks pass")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Publish the records" })).not.toBeInTheDocument();
  });
});

describe("the mail module's entries", () => {
  it("adds a mail card to the home screen", async () => {
    render("/");
    expect(await screen.findByText("1 mail domain with 1 mailbox")).toBeInTheDocument();
    expect(await screen.findByText("1 message waits in the queue")).toBeInTheDocument();
    expect(screen.getByText("1 message is held in quarantine")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open mail" })).toHaveAttribute("href", "/mail");
  });

  it("says so on the home screen when there are no mail domains, and offers adding one", async () => {
    const { api } = panel({
      "GET /api/v1/mail/domains": () => json({ items: [] }),
      "GET /api/v1/mail/mailboxes": () => json({ items: [] }),
    });
    render("/", api);
    expect(await screen.findByText("No mail domains yet")).toBeInTheDocument();
    expect(screen.queryByText(/with no mailboxes/)).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Add a mail domain" })).toHaveAttribute(
      "href",
      "/mail/domains/new",
    );
  });

  it("opens a domain's checks and a mailbox's trace from the command bar", () => {
    const navigate = vi.fn();
    const command = (id: string) => {
      const found = mailRest.resourceCommands?.find((c) => c.id === id);
      if (!found) {
        throw new Error(`no command ${id}`);
      }
      return found;
    };
    const base = { navigate } as unknown as CommandContext;
    void command("deliverability").run({
      ...base,
      kind: "mail.domain",
      resource: domain,
    } as unknown as ResourceCommandContext);
    expect(navigate).toHaveBeenLastCalledWith(`/mail/domains/${domain.id}?tab=deliverability`);
    void command("trace").run({
      ...base,
      kind: "mail.mailbox",
      resource: { ...mailbox, spec: { address: "jo+news@example.com" } },
    } as unknown as ResourceCommandContext);
    expect(navigate).toHaveBeenLastCalledWith("/mail/trace?q=jo%2Bnews%40example.com");
  });

  it("offers a relay when the network finds port 25 blocked", () => {
    const navigate = vi.fn();
    const item = { code: "mail_blocked", source: "network" } as InboxItemView;
    const provider = mailRest.inbox?.find(
      (p) => p.source === "network" && p.codes.includes("mail_blocked"),
    );
    const [action] = provider?.actions(item) ?? [];
    expect(restWords[action?.label.id as keyof typeof restWords]).toBe("Send mail through a relay");
    expect(action?.permission).toBe("mail.server.update");
    void action?.run({ item, navigate });
    expect(navigate).toHaveBeenCalledWith("/settings/mail/server");
  });

  it("has only valid messages, under the module's own ids", () => {
    const broken: string[] = [];
    for (const [id, text] of Object.entries({ ...entry, ...screenMessages, ...errorWords })) {
      if (!id.startsWith("mail.") && !id.startsWith("error.mail.")) {
        broken.push(`${id}: not the module's`);
      }
      try {
        parse(text, { requiresOtherClause: true });
      } catch (e) {
        broken.push(`${id}: ${(e as Error).message}`);
      }
    }
    expect(broken).toEqual([]);
    // The screens' and the errors' catalogs load apart from the entry's and
    // the rest's, so none of them share ids.
    const ids = [entry, screenMessages, errorWords].flatMap((catalog) => Object.keys(catalog));
    expect(ids.length).toBe(new Set(ids).size);
    expect(Object.keys(errorWords).every((id) => id.startsWith("error.mail."))).toBe(true);
  });

  it("gives every route a screen and a title in the module's catalog", () => {
    const paths = (mail.routes ?? []).map((r) => r.path);
    expect(new Set(paths).size).toBe(paths.length);
    for (const route of mail.routes ?? []) {
      expect(Object.hasOwn(entry, route.title.id as string), route.path).toBe(true);
      expect(typeof route.screen).toBe("function");
    }
  });
});

describe("the mail forms' helpers", () => {
  it("makes up passwords easy to read out", () => {
    const password = makePassword(new Uint8Array(20).map((_, i) => i * 13));
    expect(password).toMatch(/^[a-zA-Z2-9]{5}(-[a-zA-Z2-9]{5}){3}$/);
    expect(password).not.toMatch(/[01lIoO]/);
    expect(makePassword()).not.toBe(makePassword());
  });

  it("keeps the lines of a list that say something, in lowercase", () => {
    expect(lines([" Jo@Example.com ", "", "  ", "pat@example.com"])).toEqual([
      "jo@example.com",
      "pat@example.com",
    ]);
  });

  it("reads sizes and counts, leaving empty or broken ones out", () => {
    expect(numberOrUndefined("")).toBeUndefined();
    expect(numberOrUndefined("ten")).toBeUndefined();
    expect(numberOrUndefined(" 250 ")).toBe(250);
    expect(numberOrUndefined("2.6")).toBe(3);
  });

  it("names owners and domains the way lists ask for them", () => {
    expect(scopeParam({ level: "server" })).toBeUndefined();
    expect(scopeParam(account)).toBe(`account:${account.id}`);
    expect(mailboxQuery(mailbox)).toEqual({ scope: `account:${account.id}`, mailbox: mailbox.id });
    expect(domainOf("jo@sub@example.com")).toBe("example.com");
    expect(domainOf("postmaster")).toBe("");
  });

  it("signs in to webmail with a posted form, never with the token in an address", () => {
    const submit = vi.spyOn(HTMLFormElement.prototype, "submit").mockImplementation(() => {});
    let posted: HTMLFormElement | undefined;
    submit.mockImplementation(function (this: HTMLFormElement) {
      posted = this;
    });
    postToWebmail({
      url: "https://mail.example.com/webmail/?_task=login&_action=racksail",
      field: "_token",
      token: "s3cr3t-token",
    } as Parameters<typeof postToWebmail>[0]);
    expect(posted?.method).toBe("post");
    expect(posted?.target).toBe("_blank");
    expect(posted?.action).not.toContain("s3cr3t-token");
    const field = posted?.querySelector("input");
    expect(field?.type).toBe("hidden");
    expect(field?.name).toBe("_token");
    expect(field?.value).toBe("s3cr3t-token");
    // The form leaves the page once it's sent.
    expect(document.querySelector("form")).toBeNull();
    submit.mockRestore();
  });
});
