import { parse } from "@formatjs/icu-messageformat-parser";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { shellMessages } from "@/lib/i18n";
import { axeTimeout, axeViolations } from "@/test/axe";
import { fakeApi, json, renderShell } from "@/test/render";
import { changeSet } from "@/test/resources";
import type { DnsRecord, Zone } from "./api";
import dns from "./index";
import entry from "./messages/en.json";
import screens from "./messages/screens/en.json";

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
  it("keep the screens' words apart from what loads with the shell, all valid", () => {
    const broken: string[] = [];
    for (const [id, text] of Object.entries(screens)) {
      expect(id.startsWith("dns."), id).toBe(true);
      expect(Object.hasOwn(entry, id), id).toBe(false);
      try {
        parse(text, { requiresOtherClause: true });
      } catch (error) {
        broken.push(`${id}: ${(error as Error).message}`);
      }
    }
    expect(broken).toEqual([]);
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

  it("adds a zone through its preview, checking the name first", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/dns/zones": () => json(changeSet({ id: "chg_zone", title: "Create zone" })),
    });
    render("/dns/zones/new", api);
    const dialog = await screen.findByRole("dialog", { name: "Add a zone" });
    await user.type(within(dialog).getByRole("textbox", { name: /Domain/ }), "not a domain");
    await user.click(within(dialog).getByRole("button", { name: "Preview" }));
    expect(
      await within(dialog).findByText("Enter a domain name, such as example.com."),
    ).toBeInTheDocument();
    expect(sent.some((s) => s.method === "POST")).toBe(false);
    const name = within(dialog).getByRole("textbox", { name: /Domain/ });
    await user.clear(name);
    await user.type(name, "Example.ORG.");
    await user.click(within(dialog).getByRole("button", { name: "Preview" }));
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
    await user.click(within(dialog).getByRole("button", { name: "Preview" }));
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
    expect(await screen.findByText(/Zones, records, DNSSEC/)).toBeInTheDocument();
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
      expect(within(bar).getByRole("button", { name: "Review changes" })).toBeEnabled(),
    );
    await user.click(within(bar).getByRole("button", { name: "Review changes" }));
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
    expect(screen.getByRole("button", { name: "Review changes" })).toBeDisabled();
  });
});

describe("a zone's other tabs", () => {
  it("show the DS record in the parts registrars ask for", async () => {
    render(`/dns/zones/${zoneId}/dnssec`);
    expect(await screen.findByText("DS records for the registrar")).toBeInTheDocument();
    expect(screen.getByText("40001", { selector: "dd" })).toBeInTheDocument();
    expect(screen.getByText("13 (ECDSAP256SHA256)")).toBeInTheDocument();
    expect(screen.getByText("2 (SHA-256)")).toBeInTheDocument();
  });

  it("give the registrar's name servers and host records", async () => {
    render(`/dns/zones/${zoneId}/nameservers`);
    expect(await screen.findByText("ns2.example.com")).toBeInTheDocument();
    expect(
      screen.getByRole("heading", { name: "Host records for the registrar" }),
    ).toBeInTheDocument();
    expect(screen.getByText("203.0.113.10")).toBeInTheDocument();
  });

  it("ask servers outside this one about propagation only when asked", async () => {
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
