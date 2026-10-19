import { parse } from "@formatjs/icu-messageformat-parser";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { MessageDescriptor } from "react-intl";
import { describe, expect, it } from "vitest";
import { shellMessages } from "@/lib/i18n";
import type { InboxItemView } from "@/modules/types";
import { fakeApi, json, renderShell, renderWithProviders } from "@/test/render";
import { changeSet, webhookKind } from "@/test/resources";
import type { Customer, UsageLine } from "./api";
import { dailyValues, perOf, UsageList } from "./components";
import hosting from "./index";
import messages from "./messages/en.json";
import screenMessages from "./messages/screens/en.json";
import { slugFrom } from "./open-account";
import { worstLine } from "./screens/customers";
import { codeFrom, fromInput, toInput } from "./screens/plan";
import { words } from "./screens/reseller-edit";
import EmailSettings, { emailTemplates, unknownVariables } from "./settings/emails";
import { loadHostingWords } from "./words";

const catalog: Record<string, string> = messages;
const screenCatalog: Record<string, string> = screenMessages;
// The shell's words; the module's screens load their own as they would in the panel.
const allMessages = { ...shellMessages, ...catalog };
const gib = 1024 ** 3;
const now = "2026-10-19T12:00:00Z";

function line(
  meter: string,
  title: string,
  value: number,
  limit: number,
  unit: UsageLine["unit"] = "count",
): UsageLine {
  const percent = Math.round((value / limit) * 100);
  return {
    meter,
    title,
    unit,
    value,
    limit,
    percent,
    level: percent >= 100 ? "over" : percent >= 80 ? "warning" : "ok",
  };
}

function customer(
  id: string,
  account: string,
  spec: Partial<Customer["spec"]>,
  status: Customer["status"],
): Customer {
  return {
    id,
    kind: "hosting.customer",
    scope: { level: "account", id: account },
    spec: { plan: "plan_starter", ...spec },
    status: { phase: "ready", ...status },
    createdAt: now,
    updatedAt: now,
    generation: 1,
    revision: 1,
  };
}

const customers: Customer[] = [
  customer(
    "cust_acme",
    "acct_acme",
    {},
    {
      plan: { name: "Starter" },
      usage: [
        line("hosting.disk", "Disk space", 9.2 * gib, 10 * gib, "bytes"),
        line("web.sites", "Sites", 2, 5),
      ],
    },
  ),
  customer(
    "cust_bolt",
    "acct_bolt",
    { state: "suspended", suspension: { reason: "billing" } },
    { plan: { name: "Starter" }, state: "suspended", suspendedAt: now, usage: [] },
  ),
  customer(
    "cust_core",
    "acct_core",
    { plan: "plan_business", throttle: { reason: "Too many processes" } },
    {
      plan: { name: "Business" },
      throttled: true,
      throttledAt: now,
      usage: [line("mail.sent", "Emails sent", 120, 100, "per-hour")],
    },
  ),
];

const account = (id: string, name: string, slug: string) => ({
  id,
  kind: "core.account",
  scope: { level: "server" },
  spec: { name, slug },
  createdAt: now,
  updatedAt: now,
  generation: 1,
  revision: 1,
});

type Route = (request: Request) => Response | Promise<Response>;

function panel(more: Record<string, Route> = {}) {
  return fakeApi({
    ...more,
    "GET /api/v1/hosting/customers": () => json({ items: customers }),
    "GET /api/v1/core/accounts": () =>
      json({
        items: [
          account("acct_acme", "Acme", "acme"),
          account("acct_bolt", "Bolt", "bolt"),
          account("acct_core", "Core", "core"),
        ],
      }),
    "GET /api/v1/hosting/plans": () => json({ items: [] }),
    "GET /api/v1/hosting/overview": () =>
      json({
        accounts: 3,
        active: 2,
        suspended: 1,
        terminated: 0,
        overLimit: 1,
        warning: 1,
        throttled: 1,
      }),
  });
}

function show(path: string) {
  return renderShell({ modules: [hosting], messages: allMessages, path, api: panel() });
}

describe("the hosting module's entry", () => {
  it("names only messages its catalog has", () => {
    const ids: (MessageDescriptor | undefined)[] = [
      hosting.name,
      hosting.description,
      ...(hosting.nav ?? []).map((n) => n.label),
      ...(hosting.routes ?? []).map((r) => r.title),
      ...(hosting.homeCards ?? []).map((c) => c.title),
      ...(hosting.settings ?? []).flatMap((s) => [s.title, s.description]),
      ...(hosting.commands ?? []).map((c) => c.label),
      ...(hosting.tabs ?? []).map((t) => t.title),
      ...(hosting.assistantHints ?? []).flatMap((h) => [h.description, ...(h.examples ?? [])]),
    ];
    const item = { source: "hosting", code: "over_limit" } as InboxItemView;
    for (const provider of hosting.inbox ?? []) {
      ids.push(...provider.actions(item).map((a) => a.label));
    }
    for (const id of ids) {
      if (id) {
        expect(Object.hasOwn(catalog, id.id as string), String(id.id)).toBe(true);
      }
    }
  });

  it("loads every screen, card, page and tab it declares", async () => {
    const parts = [
      ...(hosting.routes ?? []).map((r) => r.screen),
      ...(hosting.homeCards ?? []).map((c) => c.card),
      ...(hosting.settings ?? []).map((s) => s.page),
      ...(hosting.tabs ?? []).map((t) => t.tab),
    ];
    for (const load of parts) {
      expect((await load()).default).toBeTypeOf("function");
    }
  });

  it("has the words of everything the module puts in the inbox", () => {
    for (const code of ["over_limit", "removing", "billing_failing"]) {
      expect(catalog[`hosting.inbox.${code}`], code).toBeTruthy();
    }
  });

  it("keeps its screens' words apart from the shell's, all valid messages", async () => {
    const ids = Object.keys(screenCatalog);
    expect(ids.filter((id) => !id.startsWith("hosting."))).toEqual([]);
    expect(ids.filter((id) => Object.hasOwn(catalog, id))).toEqual([]);
    const broken: string[] = [];
    for (const [id, text] of Object.entries(screenCatalog)) {
      try {
        parse(text, { requiresOtherClause: true });
      } catch (e) {
        broken.push(`${id}: ${(e as Error).message}`);
      }
    }
    expect(broken).toEqual([]);
    expect(await loadHostingWords("en")).toEqual(screenCatalog);
    // A language without its own words gets English, and a pseudo-locale its own.
    expect(await loadHostingWords("eo")).toEqual(screenCatalog);
    expect((await loadHostingWords("en-XA"))["hosting.cancel"]).not.toBe(
      screenCatalog["hosting.cancel"],
    );
  });
});

describe("the module's helpers", () => {
  it("make a short name from a customer's name", () => {
    expect(slugFrom("Acme Widgets, Inc.")).toBe("acmewidgetsinc");
    expect(slugFrom("42 Bakery")).toBe("bakery");
    expect(slugFrom("A very long company name indeed")).toHaveLength(16);
  });

  it("find the limit an account is closest to", () => {
    expect(worstLine(customers[0]?.status?.usage)?.meter).toBe("hosting.disk");
    expect(worstLine([])).toBeUndefined();
    expect(worstLine(null)).toBeUndefined();
    // An account that uses nothing yet is close to no limit.
    expect(worstLine([line("hosting.disk", "Disk space", 0, 10 * gib, "bytes")])).toBeUndefined();
  });

  it("take sizes in GiB and leave empty limits out", () => {
    expect(toInput(10 * gib, "bytes")).toBe("10");
    expect(fromInput("2.5", "bytes")).toBe(2.5 * gib);
    expect(fromInput("", "count")).toBeUndefined();
    expect(fromInput("5", "count")).toBe(5);
    expect(toInput(undefined, "count")).toBe("");
  });

  it("make a plan's code from its name", () => {
    expect(codeFrom("Business Pro")).toBe("business-pro");
  });

  it("split lists people type", () => {
    expect(words("ns1.example.net\nns2.example.net, ns3.example.net")).toEqual([
      "ns1.example.net",
      "ns2.example.net",
      "ns3.example.net",
    ]);
  });

  it("say what a meter's amounts are per", () => {
    expect(perOf("per-hour")).toBe("hour");
    expect(perOf("bytes-per-month")).toBe("month");
    expect(perOf("bytes")).toBe("none");
  });

  it("lay out the last days' highest values, oldest first, with gaps", () => {
    const today = new Date("2026-10-19T08:00:00Z");
    expect(
      dailyValues(
        [
          { day: "2026-10-16", value: 3 },
          { day: "2026-10-18", value: 5 },
          { day: "2026-10-19", value: 4 },
          { day: "2026-09-01", value: 9 },
        ],
        4,
        today,
      ),
    ).toEqual([3, null, 5, 4]);
    expect(dailyValues(null, 2, today)).toEqual([null, null]);
  });

  it("find the variables an email doesn't have", () => {
    expect(unknownVariables("Welcome, {name}! Your plan is {plan}.", "welcome")).toEqual([]);
    expect(unknownVariables("{name} {removeAt} {nope}", "welcome")).toEqual(["removeAt", "nope"]);
    expect(unknownVariables("Until {removeAt, date, long}", "terminated")).toEqual([]);
  });
});

describe("the customers screen", () => {
  it("lists every account with its plan, state and the limit it is closest to", async () => {
    show("/hosting");
    const table = await screen.findByRole("table");
    const acme = await within(table).findByRole("row", { name: /Acme/ });
    expect(within(acme).getByText("Starter")).toBeInTheDocument();
    expect(within(acme).getByText("Disk space at 92%")).toBeInTheDocument();
    const bolt = within(table).getByRole("row", { name: /Bolt/ });
    expect(within(bolt).getByText("Suspended")).toBeInTheDocument();
    const core = within(table).getByRole("row", { name: /Core/ });
    expect(within(core).getByText("Slowed down")).toBeInTheDocument();
  });

  it("shows only the accounts of a state", async () => {
    show("/hosting");
    const table = await screen.findByRole("table");
    await within(table).findByRole("row", { name: /Acme/ });
    await userEvent.click(screen.getByRole("tab", { name: "Suspended" }));
    await waitFor(() =>
      expect(within(table).queryByRole("row", { name: /Acme/ })).not.toBeInTheDocument(),
    );
    expect(within(table).getByRole("row", { name: /Bolt/ })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("tab", { name: "Near or over a limit" }));
    expect(await within(table).findByRole("row", { name: /Core/ })).toBeInTheDocument();
    expect(within(table).queryByRole("row", { name: /Bolt/ })).not.toBeInTheDocument();
  });
});

describe("the customer screen", () => {
  it("suspends an account for the reason chosen, after a preview", async () => {
    const sent: unknown[] = [];
    const kind = {
      ...webhookKind,
      name: "hosting.customer",
      module: "hosting",
      title: "Customer",
      plural: "customers",
      prefix: "cust",
      scope: "account",
      path: "/api/v1/hosting/customers",
      actions: [
        {
          name: "suspend",
          title: "Suspend",
          summary: "Suspend the account, keeping its data",
          description: "Freezes the account's processes.",
          risk: "medium",
          hasInput: true,
        },
      ],
    };
    const api = panel({
      "GET /api/v1/kinds": () => json({ kinds: [kind] }),
      "GET /api/v1/hosting/customers/cust_acme": () => json(customers[0]),
      "POST /api/v1/hosting/customers/cust_acme/actions/suspend": async (request) => {
        sent.push({
          dryRun: new URL(request.url).searchParams.get("dryRun"),
          input: await request.json(),
        });
        return json(
          changeSet({
            title: "Suspend customer",
            changes: [
              {
                op: "action",
                action: "suspend",
                kind: "hosting.customer",
                id: "cust_acme",
                scope: { level: "account", id: "acct_acme" },
                source: { type: "request" },
                diff: [{ path: "state", op: "replace", before: "active", after: "suspended" }],
              },
            ],
          } as Parameters<typeof changeSet>[0]),
        );
      },
    });
    renderShell({
      modules: [hosting],
      messages: allMessages,
      path: "/hosting/customers/cust_acme",
      api,
    });
    await userEvent.click(await screen.findByRole("button", { name: "Suspend" }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByRole("combobox", { name: "Why" }));
    await userEvent.click(await screen.findByRole("option", { name: "Abuse" }));
    await userEvent.type(within(dialog).getByRole("textbox", { name: "Message" }), "Sending spam");
    await userEvent.click(within(dialog).getByRole("button", { name: "Preview" }));
    expect(await within(dialog).findByText("Suspend customer")).toBeInTheDocument();
    expect(sent).toEqual([{ dryRun: "true", input: { reason: "abuse", message: "Sending spam" } }]);
  });
});

describe("the usage screen", () => {
  it("puts the accounts closest to their limits first", async () => {
    show("/hosting/usage");
    const table = await screen.findByRole("table");
    await within(table).findByRole("row", { name: /Emails sent/ });
    const rows = within(table).getAllByRole("row").slice(1);
    expect(rows.map((r) => within(r).getAllByRole("cell")[1]?.textContent)).toEqual([
      "Emails sent",
      "Disk space",
      "Sites",
    ]);
    expect(within(rows[0] as HTMLElement).getByText("120 of 100 an hour")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("switch", { name: "Only close to or over a limit" }));
    await waitFor(() =>
      expect(within(table).queryByRole("row", { name: /Sites/ })).not.toBeInTheDocument(),
    );
  });
});

describe("an account's usage", () => {
  it("shows each meter's trend once two days were measured", async () => {
    const today = new Date().toISOString().slice(0, 10);
    const yesterday = new Date(Date.now() - 86_400_000).toISOString().slice(0, 10);
    renderWithProviders(
      <UsageList
        lines={[
          line("hosting.disk", "Disk space", 9.2 * gib, 10 * gib, "bytes"),
          line("web.sites", "Sites", 2, 5),
        ]}
        days={7}
        history={{
          "hosting.disk": [
            { day: yesterday, value: 8 * gib },
            { day: today, value: 9.2 * gib },
          ],
          "web.sites": [{ day: today, value: 2 }],
        }}
      />,
      { messages: { ...allMessages, ...screenCatalog } },
    );
    expect(
      await screen.findByRole("img", { name: "Disk space over the last 7 days, 9.2 GiB now" }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("img", { name: /^Sites over/ })).not.toBeInTheDocument();
  });
});

describe("the suspensions screen", () => {
  it("lists the accounts held back, with why", async () => {
    show("/hosting/suspensions");
    const table = await screen.findByRole("table");
    const bolt = await within(table).findByRole("row", { name: /Bolt/ });
    expect(within(bolt).getByText("Unpaid bill")).toBeInTheDocument();
    const core = within(table).getByRole("row", { name: /Core/ });
    expect(within(core).getByText("Too many processes")).toBeInTheDocument();
    expect(within(table).queryByRole("row", { name: /Acme/ })).not.toBeInTheDocument();
  });
});

describe("rewording a customer email", () => {
  it("starts from the words it has now and shows how it reads", async () => {
    const asked: Record<string, unknown>[] = [];
    const kind = {
      ...webhookKind,
      name: "hosting.email_template",
      module: "hosting",
      title: "Customer email",
      plural: "email-templates",
      prefix: "etpl",
      scope: "server",
      path: "/api/v1/hosting/email-templates",
      actions: [],
    };
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds: [kind] }),
      "GET /api/v1/hosting/email-templates": () => json({ items: [] }),
      "POST /api/v1/hosting/emails/preview": async (request) => {
        const body = (await request.json()) as Record<string, unknown>;
        asked.push(body);
        const subject = String(body.subject ?? "Your hosting account {account} is ready");
        return json({
          subject: subject.replace("{account}", "Example Shop").replace("{name}", "Jo Doe"),
          text: "Hello Jo Doe,\n\nYour hosting account Example Shop is ready.\n\nRacksail",
          words: {
            subject: "Your hosting account {account} is ready",
            body: "Your hosting account {account} is ready.",
            own: false,
          },
        });
      },
    });
    renderWithProviders(<EmailSettings />, { api, messages: { ...allMessages, ...screenCatalog } });
    const reword = await screen.findAllByRole("button", { name: "Reword" });
    await userEvent.click(reword[0] as HTMLElement);
    const dialog = await screen.findByRole("dialog");
    const subject = within(dialog).getByRole("textbox", { name: /Subject/ });
    await waitFor(() => expect(subject).toHaveValue("Your hosting account {account} is ready"));
    expect(
      await within(dialog).findByText("Your hosting account Example Shop is ready"),
    ).toBeInTheDocument();
    await userEvent.clear(subject);
    await userEvent.type(subject, "Welcome, {{name}");
    expect(
      await within(dialog).findByText("Welcome, Jo Doe", {}, { timeout: 3000 }),
    ).toBeInTheDocument();
    expect(asked.at(-1)).toMatchObject({
      template: "welcome",
      owner: "server",
      subject: "Welcome, {name}",
    });
  });
});

describe("the customer emails", () => {
  it("show which emails have words of their own, per language", async () => {
    const api = fakeApi({
      "GET /api/v1/hosting/email-templates": () =>
        json({
          items: [
            {
              id: "etpl_1",
              kind: "hosting.email_template",
              scope: { level: "server" },
              spec: {
                template: "welcome",
                locale: "de",
                subject: "Willkommen, {name}",
                body: "Hallo",
              },
              createdAt: now,
              updatedAt: now,
              generation: 1,
              revision: 1,
            },
          ],
        }),
    });
    renderWithProviders(<EmailSettings />, { api, messages: { ...allMessages, ...screenCatalog } });
    expect(await screen.findByText("Willkommen, {name}")).toBeInTheDocument();
    expect(screen.getByText("In de")).toBeInTheDocument();
    expect(screen.getAllByText("Racksail's words, in each customer's language")).toHaveLength(
      emailTemplates.length - 1,
    );
  });
});
