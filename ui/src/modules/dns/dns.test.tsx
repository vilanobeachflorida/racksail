import { parse } from "@formatjs/icu-messageformat-parser";
import { render as renderNode, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import type { PanelSession } from "@/lib/api/session";
import { shellMessages } from "@/lib/i18n";
import { axeTimeout, axeViolations } from "@/test/axe";
import { fakeApi, json, renderShell } from "@/test/render";
import { changeSet, hiddenKind, webhookKind } from "@/test/resources";
import type { DnsRecord, Zone } from "./api";
import dns from "./index";
import entryWords from "./messages/en.json";
import errors from "./messages/errors/en.json";
import restWords from "./messages/rest/en.json";
import screens from "./messages/screens/en.json";
import { DnsName } from "./parts";
import dnsRest from "./rest";

const entry = { ...entryWords, ...restWords };

const zoneId = "zone_01jq0000000000000000000001";
const account = "acct_01jq0000000000000000000001";

const zone: Zone = {
  id: zoneId,
  kind: "dns.zone",
  generation: 2,
  revision: 4,
  scope: { level: "account", id: account },
  createdAt: "2026-10-01T10:00:00Z",
  updatedAt: "2026-10-14T09:30:00Z",
  spec: { name: "example.com", mode: "primary", ttl: 3600 },
  status: {
    phase: "ready",
    observedGeneration: 2,
    records: 3,
    serial: 2026101401,
    nameservers: ["ns1.example.com", "ns2.example.com"],
    glue: [{ name: "ns1.example.com", addresses: ["203.0.113.10"] }],
    dnssec: {
      signed: true,
      algorithm: "ECDSAP256SHA256",
      ds: ["40001 13 2 2A3F4C5D6E7F8091A2B3C4D5E6F708192A3B4C5D6E7F8091A2B3C4D5E6F70819"],
      keys: [
        {
          tag: 40001,
          ksk: true,
          algorithm: 13,
          state: "active",
          createdAt: "2026-10-01T10:00:00Z",
        },
        {
          tag: 31337,
          ksk: false,
          algorithm: 13,
          state: "active",
          createdAt: "2026-10-01T10:00:00Z",
        },
      ],
    },
  },
};

function record(id: string, spec: Partial<DnsRecord["spec"]>): DnsRecord {
  return {
    id,
    kind: "dns.record",
    generation: 1,
    revision: 2,
    scope: zone.scope,
    createdAt: "2026-10-01T10:00:00Z",
    updatedAt: "2026-10-01T10:00:00Z",
    spec: { zone: zoneId, name: "@", type: "A", value: "203.0.113.10", ...spec },
    status: { phase: "ready" },
  };
}

const records = [
  record("rec_01jq0000000000000000000001", { name: "@", type: "A", value: "203.0.113.10" }),
  record("rec_01jq0000000000000000000002", { name: "www", type: "CNAME", value: "example.com" }),
  record("rec_01jq0000000000000000000003", { name: "@", type: "MX", value: "10 mail.example.com" }),
];

type Route = (request: Request) => Response | Promise<Response>;

/** A panel serving the zone and its records, which records what it's sent. */
function panel(routes: Record<string, Route> = {}) {
  const sent: { method: string; path: string; search: string; body: unknown }[] = [];
  const all: Record<string, Route> = {
    "GET /api/v1/kinds": () => json({ kinds: [] }),
    "GET /api/v1/events": () => json({ events: [] }),
    "GET /api/v1/jobs": () => json({ jobs: [] }),
    "GET /api/v1/operations": () => json({ operations: [] }),
    "GET /api/v1/changesets": () => json({ changeSets: [] }),
    "GET /api/v1/core/accounts": () =>
      json({
        items: [
          {
            id: account,
            kind: "core.account",
            generation: 1,
            revision: 1,
            scope: { level: "account", id: account },
            createdAt: "2026-10-01T10:00:00Z",
            updatedAt: "2026-10-01T10:00:00Z",
            spec: { name: "Acme", slug: "acme" },
          },
        ],
      }),
    "GET /api/v1/dns/zones": () => json({ items: [zone] }),
    [`GET /api/v1/dns/zones/${zoneId}`]: () => json(zone),
    [`GET /api/v1/dns/zones/${zoneId}/changes`]: () => json({ changes: [] }),
    "GET /api/v1/dns/records": () => json({ items: records }),
    "GET /api/v1/dns/connections": () => json({ items: [] }),
    "GET /api/v1/dns/secondaries": () => json({ items: [] }),
    [`POST /api/v1/dns/zones/${zoneId}/lint`]: () => json({ findings: [] }),
    ...routes,
  };
  const api = fakeApi(
    Object.fromEntries(
      Object.entries(all).map(([key, route]) => [
        key,
        async (request: Request) => {
          const url = new URL(request.url);
          const text = request.method === "GET" ? "" : await request.clone().text();
          sent.push({
            method: request.method,
            path: url.pathname,
            search: url.search,
            body: text ? JSON.parse(text) : undefined,
          });
          return route(request);
        },
      ]),
    ),
  );
  return { api, sent };
}

function render(
  path: string,
  api = panel().api,
  states: Record<string, "on" | "off"> = { dns: "on" },
) {
  return renderShell({
    modules: [dns],
    messages: { ...shellMessages, ...entry },
    path,
    api,
    states,
  });
}

describe("the DNS module's catalogs", () => {
  it("keep the screens' words and the errors' apart from what loads with the shell, all valid", () => {
    const broken: string[] = [];
    const check = (catalog: Record<string, string>, prefix: string) => {
      for (const [id, text] of Object.entries(catalog)) {
        expect(id.startsWith(prefix), id).toBe(true);
        try {
          parse(text, { requiresOtherClause: true });
        } catch (error) {
          broken.push(`${id}: ${(error as Error).message}`);
        }
      }
    };
    check(screens, "dns.");
    check(errors, "error.dns.");
    expect(broken).toEqual([]);
    const ids = [entry, screens, errors].flatMap((catalog) => Object.keys(catalog));
    expect(ids.filter((id, i) => ids.indexOf(id) !== i)).toEqual([]);
    expect(Object.keys(entry).filter((id) => id.startsWith("error."))).toEqual([]);
  });

  it("name the module's kinds", () => {
    for (const kind of ["zone", "record", "nameservers", "secondary", "connection", "settings"]) {
      expect(Object.hasOwn(entry, `dns.kinds.${kind}.title`), kind).toBe(true);
    }
    expect(entry["dns.inbox.ds_waiting"]).toContain("{zone}");
  });
});

describe("the zones list", () => {
  it("lists the zones with their state and signing, and leads to each", {
    timeout: axeTimeout(1),
  }, async () => {
    render("/dns");
    expect(await screen.findByRole("heading", { level: 1, name: "DNS zones" })).toBeInTheDocument();
    const link = await screen.findByRole("link", { name: "example.com" });
    expect(link).toHaveAttribute("href", `/dns/zones/${zoneId}`);
    expect(screen.getByText("Signed")).toBeInTheDocument();
    expect(await screen.findByText("Acme")).toBeInTheDocument();
    expect(await axeViolations(document.body)).toEqual([]);
  });

  it("adds a zone through its preview, checking the name first", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/dns/zones": () => json(changeSet({ id: "chg_zone", title: "Create zone" })),
    });
    render("/dns/zones/new", api);
    const dialog = await screen.findByRole("dialog", { name: "Add a zone" });
    expect(await axeViolations(dialog)).toEqual([]);
    await user.type(within(dialog).getByRole("textbox", { name: /Domain/ }), "not a domain");
    await user.click(within(dialog).getByRole("button", { name: "Preview the change" }));
    expect(
      await within(dialog).findByText("Enter a domain name, such as example.com."),
    ).toBeInTheDocument();
    expect(sent.some((s) => s.method === "POST")).toBe(false);
    const name = within(dialog).getByRole("textbox", { name: /Domain/ });
    await user.clear(name);
    await user.type(name, "Example.ORG.");
    await user.click(within(dialog).getByRole("button", { name: "Preview the change" }));
    await waitFor(() =>
      expect(sent.some((s) => s.path === "/api/v1/dns/zones" && s.method === "POST")).toBe(true),
    );
    const request = sent.find((s) => s.path === "/api/v1/dns/zones" && s.method === "POST");
    expect(request?.search).toBe("?dryRun=true");
    expect(request?.body).toMatchObject({
      scope: { level: "server" },
      spec: { name: "example.org" },
    });
    expect((request?.body as { id?: string } | undefined)?.id).toMatch(/^zone_/);
    expect(
      await screen.findByRole("dialog", { name: "Add the zone example.org" }),
    ).toBeInTheDocument();
  });

  it("adds a zone for the account it was asked for from", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/dns/zones": () => json(changeSet({ id: "chg_zone", title: "Create zone" })),
    });
    render(`/dns/zones/new?owner=account:${account}`, api);
    const dialog = await screen.findByRole("dialog", { name: "Add a zone" });
    expect(await within(dialog).findByRole("combobox", { name: "Belongs to" })).toHaveTextContent(
      "Acme",
    );
    await user.type(within(dialog).getByRole("textbox", { name: /Domain/ }), "example.net");
    await user.click(within(dialog).getByRole("button", { name: "Preview the change" }));
    await waitFor(() =>
      expect(sent.some((s) => s.path === "/api/v1/dns/zones" && s.method === "POST")).toBe(true),
    );
    const request = sent.find((s) => s.path === "/api/v1/dns/zones" && s.method === "POST");
    expect(request?.body).toMatchObject({
      scope: { level: "account", id: account },
      spec: { name: "example.net" },
    });
  });

  it("shows what the module does while it's off", async () => {
    render("/dns", panel().api, { dns: "off" });
    expect(await screen.findByText(/Zones and records, DNSSEC/)).toBeInTheDocument();
  });
});

describe("DNS names", () => {
  it("may wrap after each dot, and read and copy as they are", () => {
    const { container } = renderNode(<DnsName name="www.review-example.net" />);
    expect(container.textContent).toBe("www.review-example.net");
    const breaks = [...container.querySelectorAll("wbr")];
    expect(breaks.map((b) => b.previousSibling?.textContent)).toEqual(["www.", "review-example."]);
    expect(renderNode(<DnsName name="localhost" />).container.querySelector("wbr")).toBeNull();
  });
});

describe("a zone's records", () => {
  it("are edited where they are and go to the zone as one change", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/changesets": () =>
        json(changeSet({ id: "chg_records", title: "Change the records" })),
    });
    render(`/dns/zones/${zoneId}`, api);
    expect(
      await screen.findByRole("heading", { level: 1, name: "example.com" }),
    ).toBeInTheDocument();
    const table = await screen.findByRole("table", { name: "Records of example.com" });
    expect(within(table).getByText("10 mail.example.com")).toBeInTheDocument();
    // A record's name wraps between its labels, not inside one.
    const named = within(table).getByText("www").parentElement;
    expect(named?.textContent).toBe("www.example.com");
    expect(named?.querySelectorAll("wbr")).toHaveLength(2);
    expect(named).toHaveClass("wrap-anywhere");
    expect(named).not.toHaveClass("break-all");
    expect(await axeViolations(document.body)).toEqual([]);

    await user.click(within(table).getByRole("button", { name: "Edit www CNAME" }));
    const value = within(table).getByRole("textbox", { name: "Value" });
    await user.clear(value);
    await user.type(value, "lb.example.net{Enter}");
    await user.click(within(table).getByRole("button", { name: "Delete @ MX" }));
    await user.click(screen.getByRole("button", { name: "Add a record" }));
    const [name] = within(table).getAllByRole("textbox", { name: "Name" });
    await user.type(name as HTMLElement, "mail");
    const [added] = within(table).getAllByRole("textbox", { name: "Value" });
    await user.type(added as HTMLElement, "203.0.113.25");

    const bar = screen.getByRole("region", { name: "Unsaved changes" });
    expect(
      within(bar).getByText("3 unsaved changes: 1 added, 1 changed, 1 deleted"),
    ).toBeInTheDocument();
    await waitFor(() =>
      expect(within(bar).getByRole("button", { name: "Preview the change" })).toBeEnabled(),
    );
    await user.click(within(bar).getByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(sent.some((s) => s.path === "/api/v1/changesets")).toBe(true));
    const request = sent.find((s) => s.path === "/api/v1/changesets");
    expect(request?.search).toBe("?dryRun=true");
    expect(request?.body).toEqual({
      title: "Change the records of example.com",
      changes: [
        { op: "delete", kind: "dns.record", id: "rec_01jq0000000000000000000003", revision: 2 },
        {
          op: "update",
          kind: "dns.record",
          id: "rec_01jq0000000000000000000002",
          revision: 2,
          spec: { zone: zoneId, name: "www", type: "CNAME", value: "lb.example.net" },
        },
        {
          op: "create",
          kind: "dns.record",
          scope: zone.scope,
          spec: { zone: zoneId, name: "mail", type: "A", value: "203.0.113.25" },
        },
      ],
    });
    // The linter saw the records as the editor had them.
    const lint = sent.filter((s) => s.path.endsWith("/lint")).at(-1);
    const linted = (lint?.body as { records?: { key: string }[] } | undefined)?.records ?? [];
    expect(linted.map((r) => r.key)).toContain("rec_01jq0000000000000000000002");
  });

  it("show what the linter finds under the record, and keep errors from the zone", async () => {
    const user = userEvent.setup();
    const { api } = panel({
      [`POST /api/v1/dns/zones/${zoneId}/lint`]: async (request) => {
        const body = (await request.json()) as {
          records: { key: string; name: string; type: string }[];
        };
        const clash = body.records.find((r) => r.name === "www" && r.type === "A");
        return json({
          findings: clash
            ? [
                {
                  code: "cname_conflict",
                  severity: "error",
                  record: "rec_01jq0000000000000000000002",
                  name: "www",
                  type: "CNAME",
                  message: "A CNAME can't share www with other records.",
                },
              ]
            : [],
        });
      },
    });
    render(`/dns/zones/${zoneId}`, api);
    const table = await screen.findByRole("table", { name: "Records of example.com" });
    await user.click(screen.getByRole("button", { name: "Add a record" }));
    const [name] = within(table).getAllByRole("textbox", { name: "Name" });
    await user.type(name as HTMLElement, "www");
    const [value] = within(table).getAllByRole("textbox", { name: "Value" });
    await user.type(value as HTMLElement, "203.0.113.30");
    expect(
      await within(table).findByText("A CNAME can't share www with other records."),
    ).toBeInTheDocument();
    expect(await screen.findByText("1 error")).toBeInTheDocument();
    expect(screen.getByText("Fix the error first.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Preview the change" })).toBeDisabled();
  });

  it("say when another resource keeps them, leading to it only when it has a screen", async () => {
    // A site has screens; the publication that keeps a mesh's records
    // doesn't, as its kind is hidden.
    const siteKind = {
      ...webhookKind,
      name: "web.site",
      module: "web",
      title: "Site",
      plural: "sites",
      prefix: "site",
    };
    const publicationKind = {
      ...hiddenKind,
      name: "core.publication",
      title: "Publication",
      plural: "publications",
      prefix: "pub",
    };
    const site = "site_01jq0000000000000000000001";
    const kept = (id: string, owner: string, spec: Partial<DnsRecord["spec"]>): DnsRecord => ({
      ...record(id, spec),
      labels: { "racksail.com/owner": owner },
    });
    const { api } = panel({
      "GET /api/v1/kinds": () => json({ kinds: [siteKind, publicationKind] }),
      "GET /api/v1/dns/records": () =>
        json({
          items: [
            ...records,
            kept("rec_01jq0000000000000000000004", site, { name: "shop", value: "203.0.113.20" }),
            kept("rec_01jq0000000000000000000005", "pub_01jq0000000000000000000001", {
              name: "mesh",
              value: "203.0.113.30",
            }),
          ],
        }),
    });
    render(`/dns/zones/${zoneId}`, api);
    const table = await screen.findByRole("table", { name: "Records of example.com" });
    const row = (name: string) => within(table).getByText(name).closest("tr") as HTMLElement;
    expect(
      await within(row("shop")).findByRole("link", { name: "Kept for another resource" }),
    ).toHaveAttribute("href", `/web/sites/${site}`);
    expect(within(row("mesh")).getByText("Kept for another resource")).toBeInTheDocument();
    expect(
      within(row("mesh")).queryByRole("link", { name: "Kept for another resource" }),
    ).not.toBeInTheDocument();
    expect(within(row("www")).queryByText("Kept for another resource")).not.toBeInTheDocument();
  });
});

describe("a zone's other tabs", () => {
  it("show the DS record in the parts registrars ask for", { timeout: axeTimeout(1) }, async () => {
    render(`/dns/zones/${zoneId}/dnssec`);
    expect(await screen.findByText("DS records for the registrar")).toBeInTheDocument();
    expect(screen.getByText("40001", { selector: "dd" })).toBeInTheDocument();
    expect(screen.getByText("13 (ECDSAP256SHA256)")).toBeInTheDocument();
    expect(screen.getByText("2 (SHA-256)")).toBeInTheDocument();
    expect(await axeViolations(document.body)).toEqual([]);
  });

  it("give the registrar's name servers and host records", { timeout: axeTimeout(1) }, async () => {
    render(`/dns/zones/${zoneId}/nameservers`);
    expect(await screen.findByText("ns2.example.com")).toBeInTheDocument();
    expect(
      screen.getByRole("heading", { name: "Host records for the registrar" }),
    ).toBeInTheDocument();
    expect(screen.getByText("203.0.113.10")).toBeInTheDocument();
    expect(await axeViolations(document.body)).toEqual([]);
  });

  it("ask servers outside this one about propagation only when asked", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      [`GET /api/v1/dns/zones/${zoneId}/propagation`]: () =>
        json({
          name: "example.com",
          type: "A",
          expected: ["203.0.113.10"],
          checkedAt: "2026-10-15T12:00:00Z",
          answers: [
            {
              server: "Cloudflare",
              address: "1.1.1.1",
              authoritative: false,
              status: "match",
              values: ["203.0.113.10"],
              ttl: 300,
              milliseconds: 12,
            },
            {
              server: "ns1.example.com",
              address: "203.0.113.10",
              authoritative: true,
              status: "differs",
              values: ["203.0.113.11"],
              ttl: 3600,
              milliseconds: 3,
            },
          ],
        }),
    });
    render(`/dns/zones/${zoneId}/propagation`, api);
    const check = await screen.findByRole("button", { name: "Check now" });
    expect(sent.some((s) => s.path.endsWith("/propagation"))).toBe(false);
    await user.click(check);
    expect(
      await screen.findByText("1 of 2 servers answer for example.com A with what the zone has."),
    ).toBeInTheDocument();
    expect(screen.getByText("Up to date")).toBeInTheDocument();
    expect(screen.getByText("Different")).toBeInTheDocument();
    expect(sent.find((s) => s.path.endsWith("/propagation"))?.search).toBe("?name=%40&type=A");
    expect(await axeViolations(document.body)).toEqual([]);
  });
});

describe("importing a zone", () => {
  it("reads an uploaded zone file, shows what it read and imports what was chosen", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/dns/import/preview": () =>
        json({
          zone: {
            name: "example.net",
            ttl: 3600,
            records: [
              { name: "@", type: "A", value: "203.0.113.20" },
              { name: "www", type: "CNAME", value: "example.net" },
            ],
            skipped: [
              { name: "old.example.net", type: "HINFO", reason: "zones here don't hold it" },
            ],
          },
          findings: [],
        }),
      "POST /api/v1/dns/zones/import": () =>
        json(changeSet({ id: "chg_import", title: "Import example.net" })),
    });
    render("/dns/import", api);
    await user.type(await screen.findByRole("textbox", { name: /Domain/ }), "example.net");
    const input = document.querySelector<HTMLInputElement>('input[type="file"]');
    expect(input).not.toBeNull();
    const file = new File(
      ["@ 3600 IN A 203.0.113.20\nwww 3600 IN CNAME example.net.\n"],
      "example.net.zone",
      {
        type: "text/plain",
      },
    );
    await user.click(screen.getByRole("button", { name: "Upload a zone file" }));
    await user.upload(input as HTMLInputElement, file);
    await waitFor(() =>
      expect(screen.getByRole("textbox", { name: /Zone file/ })).toHaveValue(
        "@ 3600 IN A 203.0.113.20\nwww 3600 IN CNAME example.net.\n",
      ),
    );
    await user.click(screen.getByRole("button", { name: "Read the records" }));
    expect(await screen.findByText("2 records read for example.net")).toBeInTheDocument();
    expect(screen.getByText("1 record left out")).toBeInTheDocument();
    const preview = sent.find((s) => s.path === "/api/v1/dns/import/preview");
    expect(preview?.body).toMatchObject({
      name: "example.net",
      source: "file",
      scope: { level: "server" },
    });

    await user.click(screen.getByRole("checkbox", { name: /www CNAME/ }));
    await user.click(screen.getByRole("button", { name: "Preview importing 1 record" }));
    await waitFor(() => expect(sent.some((s) => s.path === "/api/v1/dns/zones/import")).toBe(true));
    const request = sent.find((s) => s.path === "/api/v1/dns/zones/import");
    expect(request?.search).toBe("?dryRun=true");
    expect(request?.body).toMatchObject({
      name: "example.net",
      source: "file",
      records: [{ name: "@", type: "A", value: "203.0.113.20" }],
    });
  });
});

describe("the server's DNS settings", () => {
  it("save the zones' defaults through a preview", { timeout: axeTimeout(1) }, async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "GET /api/v1/dns/settings": () => json({ items: [] }),
      "GET /api/v1/dns/nameservers": () => json({ items: [] }),
      "POST /api/v1/dns/settings": () =>
        json(changeSet({ id: "chg_settings", title: "Create DNS settings" })),
    });
    render("/settings/dns/server", api);
    expect(await screen.findByRole("heading", { level: 1, name: "DNS" })).toBeInTheDocument();
    const defaults = (await screen.findByText("Zone defaults")).closest("form") as HTMLElement;
    expect(await axeViolations(document.body)).toEqual([]);
    await user.type(within(defaults).getByRole("textbox", { name: /^TTL/ }), "600");
    await user.click(within(defaults).getByRole("button", { name: "Preview the change" }));
    await waitFor(() =>
      expect(sent.some((s) => s.path === "/api/v1/dns/settings" && s.method === "POST")).toBe(true),
    );
    const request = sent.find((s) => s.path === "/api/v1/dns/settings" && s.method === "POST");
    expect(request?.search).toBe("?dryRun=true");
    expect(request?.body).toEqual({ spec: { ttl: 600 } });
  });

  it("keep the forwarders while the local resolver is off, which Knot DNS asks for DS records then", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "GET /api/v1/dns/settings": () => json({ items: [] }),
      "GET /api/v1/dns/nameservers": () => json({ items: [] }),
      "POST /api/v1/dns/settings": () =>
        json(changeSet({ id: "chg_settings", title: "Create DNS settings" })),
      "POST /api/v1/dns/nameservers": () =>
        json(changeSet({ id: "chg_ns", title: "Create name servers" })),
    });
    render("/settings/dns/server", api);
    const resolver = (await screen.findByText("Local resolver")).closest("form") as HTMLElement;
    await user.click(within(resolver).getByRole("checkbox", { name: "Run the local resolver" }));
    expect(within(resolver).getByText(/asks Quad9's public resolvers/)).toBeInTheDocument();
    expect(within(resolver).queryByRole("checkbox", { name: /Keep the server's/ })).toBeNull();
    await user.type(
      within(resolver).getByRole("textbox", { name: /Forward questions to/ }),
      "192.0.2.53",
    );
    expect(await axeViolations(resolver)).toEqual([]);
    await user.click(within(resolver).getByRole("button", { name: "Preview the change" }));
    await waitFor(() =>
      expect(sent.some((s) => s.path === "/api/v1/dns/settings" && s.method === "POST")).toBe(true),
    );
    expect(
      sent.find((s) => s.path === "/api/v1/dns/settings" && s.method === "POST")?.body,
    ).toEqual({ spec: { resolver: { disabled: true, forwarders: ["192.0.2.53"] } } });

    // The server's name servers, which resellers' customers' zones name
    // under the resellers' own names instead.
    const names = screen
      .getByText("Name servers", { selector: "[data-slot=card-title]" })
      .closest("form") as HTMLElement;
    expect(within(names).getByText(/name the reseller's own names/)).toBeInTheDocument();
  });
});

describe("a zone's templates", () => {
  // A recipe's placeholder, as the catalog writes it.
  const input = (name: string) => `\${inputs.${name}}`;
  const item = {
    catalog: "cat_01jq0000000000000000000001",
    catalogName: "official",
    catalogTitle: "Racksail",
    id: "fastmail",
    kind: "dns-template",
    licenseClass: "open-source",
    name: "Fastmail",
    official: true,
    path: "dns-templates/fastmail/recipe.yaml",
    sha256: "0".repeat(64),
    summary: "The records Fastmail needs.",
    version: "1",
  };
  const recipe = {
    inputs: [
      { name: "zone", type: "resource", label: "Zone", kind: "dns.zone", required: true },
      { name: "domain", type: "domain", label: "Domain", required: true },
    ],
    resources: [
      {
        name: "mx",
        kind: "dns.record",
        spec: { zone: input("zone"), name: "@", type: "MX", value: "10 mail.example.com" },
      },
      {
        name: "dkim",
        kind: "dns.record",
        spec: {
          zone: input("zone"),
          name: "fm1._domainkey",
          type: "CNAME",
          value: `fm1.${input("domain")}.dkim.fmhosted.com`,
        },
      },
    ],
  };

  it("show what a template adds and install it through its preview", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "GET /api/v1/catalog/items": () => json({ items: [item] }),
      [`GET /api/v1/catalog/items/${item.catalog}/fastmail`]: () => json({ ...item, recipe }),
      "POST /api/v1/catalog/install": () =>
        json(changeSet({ id: "chg_template", title: "Install Fastmail" })),
    });
    render(`/dns/zones/${zoneId}/templates`, api);
    const dialog = await screen.findByRole("dialog", { name: "Add from a template" });
    await user.click(await within(dialog).findByRole("button", { name: /Fastmail/ }));
    await user.type(await within(dialog).findByRole("textbox", { name: /Domain/ }), "example.com");
    // The values the inputs fill in show, and the record the zone has
    // already is marked as there.
    expect(within(dialog).getByText("fm1.example.com.dkim.fmhosted.com")).toBeInTheDocument();
    const mx = within(dialog).getByText("10 mail.example.com").closest("li") as HTMLElement;
    expect(within(mx).getByText("Already in the zone")).toBeInTheDocument();
    expect(within(dialog).getAllByText("Already in the zone")).toHaveLength(1);
    expect(await axeViolations(dialog)).toEqual([]);
    await user.click(within(dialog).getByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(sent.some((s) => s.path === "/api/v1/catalog/install")).toBe(true));
    const request = sent.find((s) => s.path === "/api/v1/catalog/install");
    expect(request?.search).toBe("?dryRun=true");
    expect(request?.body).toEqual({
      catalog: item.catalog,
      item: "fastmail",
      scope: zone.scope,
      inputs: { zone: zoneId, domain: "example.com" },
    });
  });

  it("say where templates come from while the catalog can't be read", async () => {
    render(`/dns/zones/${zoneId}/templates`);
    const dialog = await screen.findByRole("dialog", { name: "Add from a template" });
    expect(await within(dialog).findByText("No templates to offer")).toBeInTheDocument();
  });
});

describe("a zone's secondaries", () => {
  it("make a transfer key to give the secondary service", { timeout: axeTimeout(1) }, async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      [`PUT /api/v1/dns/zones/${zoneId}`]: () =>
        json(changeSet({ id: "chg_transfers", title: "Change the zone" })),
    });
    render(`/dns/zones/${zoneId}/transfers`, api);
    const form = (await screen.findByText("This zone's own secondaries")).closest(
      "form",
    ) as HTMLElement;
    await user.type(
      within(form).getByRole("textbox", { name: "Secondaries' addresses" }),
      "216.218.133.2",
    );
    await user.type(within(form).getByRole("textbox", { name: "Key name" }), "example-he");
    await user.click(within(form).getByRole("button", { name: "Make a key" }));
    const key = within(form).getByLabelText("Key") as HTMLInputElement;
    expect(key.type).toBe("text");
    expect(atob(key.value)).toHaveLength(32);
    expect(await axeViolations(form)).toEqual([]);
    await user.click(within(form).getByRole("button", { name: "Preview the change" }));
    await waitFor(() =>
      expect(sent.some((s) => s.path === `/api/v1/dns/zones/${zoneId}` && s.method === "PUT")).toBe(
        true,
      ),
    );
    const request = sent.find(
      (s) => s.path === `/api/v1/dns/zones/${zoneId}` && s.method === "PUT",
    );
    expect(request?.body).toMatchObject({
      spec: {
        name: "example.com",
        transfers: {
          addresses: ["216.218.133.2"],
          tsigName: "example-he",
          algorithm: "hmac-sha256",
        },
      },
      secrets: { tsigKey: key.value },
    });
  });
});

describe("a zone's history", () => {
  it("lists the changes of its records and settings, each to undo", async () => {
    const { api } = panel({
      [`GET /api/v1/dns/zones/${zoneId}/changes`]: () =>
        json({
          changes: [
            {
              id: "chg_01jq0000000000000000000003",
              title: "Change the records of example.com",
              actor: "Dana",
              state: "applied",
              changes: 3,
              undo: ["dns.record.create", "dns.record.update"],
              createdAt: "2026-10-14T09:30:00Z",
            },
            {
              id: "chg_01jq0000000000000000000002",
              title: "Roll a zone's key-signing key",
              actor: "Dana",
              state: "applied",
              changes: 0,
              createdAt: "2026-10-10T08:00:00Z",
            },
            {
              id: "chg_01jq0000000000000000000001",
              title: "Import example.com",
              state: "undone",
              changes: 12,
              undo: ["dns.zone.delete", "dns.record.delete"],
              createdAt: "2026-10-01T10:00:00Z",
            },
          ],
        }),
    });
    render(`/dns/zones/${zoneId}/history`, api);
    const link = await screen.findByRole("link", { name: "Change the records of example.com" });
    expect(link).toHaveAttribute("href", "/changes/chg_01jq0000000000000000000003");
    expect(screen.getByText("3 records or settings")).toBeInTheDocument();
    expect(screen.getByText("Changed no settings")).toBeInTheDocument();
    expect(screen.getAllByText("Dana")).toHaveLength(2);
    // Only what is applied and changed settings can be undone: not a key
    // rollover, nor what was undone already.
    const [undo, ...more] = screen.getAllByRole("button", { name: "Undo" });
    expect(more).toHaveLength(0);
    expect(undo?.closest("tr")).toHaveTextContent("Change the records of example.com");
    expect(screen.queryByRole("button", { name: "Show older changes" })).toBeNull();
  });

  it("offers undo only to someone with every permission undoing takes", async () => {
    const { api } = panel({
      [`GET /api/v1/dns/zones/${zoneId}/changes`]: () =>
        json({
          changes: [
            {
              id: "chg_01jq0000000000000000000004",
              title: "Delete a record of example.com",
              state: "applied",
              changes: 1,
              undo: ["dns.record.create"],
              createdAt: "2026-10-14T09:30:00Z",
            },
          ],
        }),
    });
    renderShell({
      modules: [dns],
      messages: { ...shellMessages, ...entry },
      path: `/dns/zones/${zoneId}/history`,
      api,
      states: { dns: "on" },
      // Someone who may change the zone's records but not add one.
      can: (permission) => permission !== "dns.record.create",
    });
    expect(
      await screen.findByRole("link", { name: "Delete a record of example.com" }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Undo" })).toBeNull();
  });

  it("reads further back past pages that found none of the zone's, and on when asked", async () => {
    const change = (n: number) => ({
      id: `chg_01jq00000000000000000000${String(n).padStart(2, "0")}`,
      title: `Change ${n}`,
      state: "applied",
      changes: 1,
      createdAt: "2026-10-14T09:30:00Z",
    });
    // A page of the newest, one that found nothing of the zone's, then
    // the oldest, which the person asks for.
    const pages: Record<string, unknown> = {
      "": { changes: Array.from({ length: 24 }, (_, i) => change(60 - i)), next: "a" },
      a: { changes: [], next: "b" },
      b: { changes: [change(30)], next: "c" },
      c: { changes: [change(10)] },
    };
    const { api, sent } = panel({
      [`GET /api/v1/dns/zones/${zoneId}/changes`]: (request) =>
        json(pages[new URL(request.url).searchParams.get("cursor") ?? ""]),
    });
    const user = userEvent.setup();
    render(`/dns/zones/${zoneId}/history`, api);
    // A page's worth: the 24 of the first page and the one past the empty page.
    expect(await screen.findByRole("link", { name: "Change 30" })).toBeInTheDocument();
    const asked = () =>
      sent.filter((s) => s.path === `/api/v1/dns/zones/${zoneId}/changes`).map((s) => s.search);
    expect(asked()).toEqual(["?limit=25", "?limit=25&cursor=a", "?limit=25&cursor=b"]);
    expect(screen.queryByRole("link", { name: "Change 10" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "Show older changes" }));
    expect(await screen.findByRole("link", { name: "Change 10" })).toBeInTheDocument();
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: "Show older changes" })).toBeNull(),
    );
  });
});

describe("reverse zones", () => {
  it("are offered only to the server's administrators", async () => {
    const who = (home: PanelSession["user"]["home"]): PanelSession => ({
      user: { id: "user_ada", name: "Ada", username: "ada", home },
      permissions: ["*"],
      modules: {},
    });
    const shown = (session: PanelSession, path: string) =>
      renderShell({
        modules: [dns],
        messages: { ...shellMessages, ...entry },
        path,
        api: panel().api,
        states: { dns: "on" },
        session,
      });
    const owner = shown(who({ level: "account", id: account }), "/dns/zones/reverse");
    expect(await screen.findByRole("heading", { level: 1, name: "DNS zones" })).toBeInTheDocument();
    // With no zones yet, the empty list offers adding the first.
    expect(await screen.findByRole("button", { name: "Add a zone" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add a reverse zone" })).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();
    // The command bar's command, which a permission can't keep from them,
    // brings them here: the screen says who adds reverse zones.
    expect(
      screen.getByText("Reverse zones are added by the server's administrators"),
    ).toBeInTheDocument();
    owner.unmount();

    shown(who({ level: "server" }), "/dns/zones");
    expect(await screen.findByRole("button", { name: "Add a reverse zone" })).toBeInTheDocument();
    expect(screen.queryByText("Reverse zones are added by the server's administrators")).toBeNull();
  });

  it("are in the command bar, which opens their dialog", () => {
    const command = dnsRest.commands?.find((c) => c.id === "reverse-zone");
    expect(command?.permission).toBe("dns.zone.create");
    expect(command?.label.id).toBe("dns.command.reverse");
    const went: string[] = [];
    void command?.run({ navigate: (to) => went.push(to) });
    expect(went).toEqual(["/dns/zones/reverse"]);
  });

  it("take a block smaller than a /24 with the name its provider gives", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/dns/zones/reverse": () =>
        json(changeSet({ id: "chg_reverse", title: "Create the reverse zone" })),
    });
    render("/dns/zones/reverse", api);
    const dialog = await screen.findByRole("dialog", { name: "Add a reverse zone" });
    const block = within(dialog).getByRole("textbox", { name: /Address block/ });
    await user.type(block, "203.0.113.0/24");
    expect(within(dialog).queryByRole("textbox", { name: /Zone name/ })).toBeNull();
    await user.clear(block);
    await user.type(block, "203.0.113.8/29");
    const name = within(dialog).getByRole("textbox", { name: /Zone name/ });
    expect(name).toHaveAttribute("placeholder", "8-29.113.0.203.in-addr.arpa");
    await user.type(name, "8-15.113.0.203.in-addr.arpa");
    expect(await axeViolations(dialog)).toEqual([]);
    await user.click(within(dialog).getByRole("button", { name: "Preview the change" }));
    await waitFor(() =>
      expect(sent.some((s) => s.path === "/api/v1/dns/zones/reverse")).toBe(true),
    );
    expect(sent.find((s) => s.path === "/api/v1/dns/zones/reverse")?.body).toEqual({
      scope: { level: "server" },
      block: "203.0.113.8/29",
      name: "8-15.113.0.203.in-addr.arpa",
      addresses: true,
    });
  });
});
