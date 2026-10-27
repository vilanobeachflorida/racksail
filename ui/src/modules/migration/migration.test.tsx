import { parse } from "@formatjs/icu-messageformat-parser";
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import type { Kind } from "@/app/screens/resources/kinds";
import { shellMessages } from "@/lib/i18n";
import { fakeApi, json, renderShell } from "@/test/render";
import { type Migration, nextStep } from "./api";
import migration from "./index";
import english from "./messages/en.json";
import errors from "./messages/errors/en.json";
import screens from "./screens/messages/en.json";

const messages = { ...shellMessages, ...english };

const migrationKind = {
  name: "migration.migration",
  module: "migration",
  title: "Migration",
  plural: "migrations",
  prefix: "mig",
  path: "/api/v1/migration/migrations",
  description: "For tests.",
  scope: "server",
  levels: [],
  risks: { create: "low", update: "low", delete: "medium" },
  actions: [],
  indexes: [],
  events: [],
  backup: { covered: false },
  spec: { type: "object", properties: { name: { type: "string" } } },
  status: { type: "object", properties: { phase: { type: "string" } } },
  inputs: {},
  outputs: {},
} as unknown as Kind;

const scanned: Migration = {
  id: "mig_01k00000000000000000000001",
  kind: "migration.migration",
  scope: { level: "server" },
  generation: 2,
  revision: 2,
  createdAt: "2026-10-26T10:00:00Z",
  updatedAt: "2026-10-26T10:05:00Z",
  spec: {
    name: "Old CWP",
    source: "cwp",
    settings: { ssh: { host: "old.example.net", user: "root", hostKey: "SHA256:abc" } },
  },
  status: {
    phase: "ready",
    stage: "scanned",
    inventory: { source: { product: "cwp" }, accounts: [] },
    plan: {
      accounts: [
        { source: "acme", slug: "acme", items: 12, sizeBytes: 2_000_000 },
        { source: "Old_User", slug: "olduser", items: 1, skip: true },
      ],
      warnings: [
        {
          code: "no_importer",
          severity: "info",
          params: { type: "dns_zone" },
          message: "Nothing on this server imports dns_zone items yet, so they stay behind",
        },
        {
          code: "source",
          severity: "warning",
          message: "hello@bluebird.example.org's password hash isn't one Racksail knows",
        },
      ],
      modules: [
        { id: "web", on: true, types: ["site"] },
        { id: "mail", on: false, types: ["mailbox"] },
      ],
      sizeBytes: 2_000_000,
    },
    htaccess: {
      "site:shop.example.com": {
        apache: true,
        lines: [
          {
            file: ".htaccess",
            line: 2,
            text: "AuthType Basic",
            outcome: "apache",
            reason: "password",
          },
        ],
      },
    },
  },
} as unknown as Migration;

function panel() {
  const sent: { method: string; path: string; body: unknown }[] = [];
  const api = fakeApi({
    "GET /api/v1/kinds": () => json({ kinds: [migrationKind] }),
    "GET /api/v1/kinds/migration.migration": () => json(migrationKind),
    "GET /api/v1/migration/migrations": () => json({ items: [scanned] }),
    [`GET /api/v1/migration/migrations/${scanned.id}`]: () => json(scanned),
    "GET /api/v1/migration/sources": () =>
      json({
        sources: [
          {
            name: "ssh",
            title: "Any server over SSH",
            description: "Mapped by hand.",
            reach: "ssh",
            mapping: true,
          },
          {
            name: "cwp",
            title: "CentOS Web Panel",
            description: "Read over SSH as root.",
            reach: "ssh",
          },
        ],
      }),
    "POST /api/v1/migration/host-keys": async (request) => {
      sent.push({
        method: "POST",
        path: "/api/v1/migration/host-keys",
        body: await request.json(),
      });
      return json({
        address: "192.0.2.10",
        keys: [{ type: "ssh-ed25519", fingerprint: "SHA256:fingerprint", key: "ssh-ed25519 AAAA" }],
      });
    },
    "GET /api/v1/changesets": () => json({ changeSets: [] }),
  });
  return { api, sent };
}

describe("the module's catalogs", () => {
  it("are valid messages under the module's id, with no id in two", () => {
    for (const catalog of [english, screens]) {
      for (const [id, text] of Object.entries(catalog)) {
        expect(id.startsWith("migration."), id).toBe(true);
        expect(() => parse(text, { requiresOtherClause: true }), id).not.toThrow();
      }
    }
    for (const [id, text] of Object.entries(errors)) {
      expect(id.startsWith("error.migration."), id).toBe(true);
      expect(() => parse(text, { requiresOtherClause: true }), id).not.toThrow();
    }
    const ids = [english, screens, errors].flatMap((c) => Object.keys(c));
    expect(ids.filter((id, i) => ids.indexOf(id) !== i)).toEqual([]);
  });
});

describe("what comes next", () => {
  it("follows the migration from its scan to its end", () => {
    const at = (status: Record<string, unknown>) =>
      nextStep({ ...scanned, status: status as Migration["status"] } as Migration, false);
    expect(at({ stage: "new" })).toBe("scan");
    expect(
      at({
        stage: "scanned",
        inventory: { accounts: [] },
        plan: { accounts: [{ source: "a", items: 1 }] },
      }),
    ).toBe("sync");
    expect(
      at({ stage: "scanned", inventory: { accounts: [] }, plan: { blocked: true } }),
    ).toBeNull();
    expect(
      at({
        stage: "synced",
        inventory: { accounts: [] },
        plan: { accounts: [{ source: "a", items: 1 }] },
      }),
    ).toBe("import");
    expect(
      at({
        stage: "imported",
        inventory: { accounts: [] },
        plan: { accounts: [{ source: "a", items: 1 }] },
        imports: [{ accounts: { a: "acct_1" }, state: "loaded" }],
      }),
    ).toBe("prepare");
    expect(
      at({
        stage: "imported",
        inventory: { accounts: [] },
        plan: { accounts: [] },
        cutover: { ttlLoweredAt: "2026-10-26T10:00:00Z" },
      }),
    ).toBe("cutover");
    expect(at({ stage: "cutover", inventory: { accounts: [] } })).toBe("finish");
    expect(at({ stage: "finished", inventory: { accounts: [] } })).toBeNull();
    expect(
      nextStep(
        {
          ...scanned,
          status: { stage: "scanned", inventory: { accounts: [] } },
        } as unknown as Migration,
        true,
      ),
    ).toBe("map");
  });
});

describe("the migrations", () => {
  it("are listed with where they are", async () => {
    const { api } = panel();
    renderShell({
      modules: [migration],
      messages,
      path: "/migration",
      api,
      states: { migration: "on" },
    });
    expect(await screen.findByRole("link", { name: "Old CWP" })).toHaveAttribute(
      "href",
      `/migration/${scanned.id}`,
    );
    expect(screen.getByText("Scanned")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Start a migration/ })).toHaveAttribute(
      "href",
      "/migration/new",
    );
  });

  it("show their plan, with its warnings, accounts and .htaccess lines", async () => {
    const { api } = panel();
    renderShell({
      modules: [migration],
      messages,
      path: `/migration/${scanned.id}`,
      api,
      states: { migration: "on" },
    });
    expect(await screen.findByRole("heading", { level: 1, name: "Old CWP" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Copy the data" })).toBeInTheDocument();
    expect(
      screen.getByText("Nothing on this server imports dns_zone items yet, so they stay behind."),
    ).toBeInTheDocument();
    expect(screen.getByText(/password hash isn't one Racksail knows/)).toBeInTheDocument();
    const rows = screen.getAllByRole("row");
    expect(within(rows[1] as HTMLElement).getByText("acme")).toBeInTheDocument();
    expect(screen.getByText("AuthType Basic")).toBeInTheDocument();
    expect(screen.getByText("Needs Apache")).toBeInTheDocument();
  });

  it("start with the source's host key confirmed", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel();
    renderShell({
      modules: [migration],
      messages,
      path: "/migration/new",
      api,
      states: { migration: "on" },
    });
    await screen.findByRole("heading", { level: 1, name: "Start a migration" });
    await user.type(screen.getByRole("textbox", { name: /Server/ }), "old.example.net");
    await user.type(screen.getByLabelText(/Password/, { selector: "input" }), "secret");
    const create = screen.getByRole("button", { name: "Create the migration" });
    expect(create).toBeDisabled();
    await user.click(screen.getByRole("button", { name: /Look up its host key/ }));
    expect(await screen.findByText("SHA256:fingerprint")).toBeInTheDocument();
    expect(sent[0]?.body).toEqual({ host: "old.example.net" });
    await user.click(
      screen.getByRole("checkbox", { name: "The fingerprint matches what the server shows" }),
    );
    expect(create).toBeEnabled();
  });
});
