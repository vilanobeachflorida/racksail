import { parse } from "@formatjs/icu-messageformat-parser";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import type { Kind } from "@/app/screens/resources/kinds";
import { shellMessages } from "@/lib/i18n";
import { fileToSend } from "@/test/files";
import { fakeApi, json, renderShell } from "@/test/render";
import { type Migration, nextStep } from "./api";
import migration from "./index";
import english from "./messages/en.json";
import errors from "./messages/errors/en.json";
import rest from "./messages/rest/en.json";
import screens from "./screens/messages/en.json";
import { keepArchive, keptArchive } from "./upload";

const messages = { ...shellMessages, ...english, ...rest };

// The kind as the binary describes it, with its UI hints, which the
// preview of a change reads its title from.
const migrationKind: Kind = {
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
  ui: { icon: "truck", titleField: "name", subtitleField: "source", hidden: true },
};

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
        {
          code: "htaccess_unread",
          severity: "warning",
          item: "site:app.example.com",
          params: { site: "app.example.com", runtime: "node" },
          message: "app.example.com's .htaccess files say things only Apache does",
        },
        {
          code: "transfer_unsupported",
          severity: "warning",
          item: "site:far.example.org",
          params: {
            item: "far.example.org",
            data: "files",
            method: "mounted",
            why: "no_place",
            place: "disk3",
            reason: "disk3 is no place of a pool the source has, nor a directory mounted here",
          },
          message:
            "The files of far.example.org can't be copied here by mounted, so it stays behind",
        },
        {
          code: "transfer_unsupported",
          severity: "warning",
          item: "database:shop",
          params: { item: "shop", data: "dump", method: "teleport", reason: "it is far away" },
          message: "The dump of shop can't be copied here by teleport, so it stays behind",
        },
        {
          code: "item_left_out",
          severity: "warning",
          item: "cron_job:acme-2",
          params: {
            item: "*/5 * * * * php report.php | mail jo@example.com",
            reason: "scheduled jobs run without a shell",
          },
          message:
            "*/5 * * * * php report.php | mail jo@example.com doesn't come over: scheduled jobs run without a shell",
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

const mapped: Migration = {
  ...scanned,
  id: "mig_01k00000000000000000000002",
  spec: {
    name: "Old VPS",
    source: "ssh",
    settings: {
      ssh: { host: "vps.example.net", user: "root", hostKey: "SHA256:abc" },
      mail: { host: "mail.example.net" },
    },
    mapping: { account: "acme", mailboxes: [{ address: "jo@example.com" }] },
  },
  status: {
    phase: "ready",
    stage: "scanned",
    inventory: { source: { product: "ssh" }, accounts: [] },
    discovery: {
      directories: [
        {
          path: "/var/www/blog",
          domain: "blog.example.org",
          runtime: "static",
          sizeBytes: 4096,
          readAs: "www-data",
        },
        { path: "/srv/shared", runtime: "static", shared: "/srv" },
      ],
      databases: [{ engine: "mariadb", name: "shop", sizeBytes: 8192 }],
    },
    mailPasswords: ["jo@example.com"],
    transfers: [
      {
        item: "site:blog.example.org",
        data: "files",
        method: "rsync",
        sizeBytes: 4096,
        copied: 10,
        readAs: "www-data",
        unreadable: 2,
        syncedAt: "2026-10-26T10:30:00Z",
      },
      {
        item: "app:plex",
        data: "config",
        method: "rsync",
        sizeBytes: 2048,
        copied: 3,
        ownersKept: 3,
        ownersRefused: 2,
        refusedOwners: ["990:990", "99:27"],
        syncedAt: "2026-10-26T10:30:00Z",
      },
    ],
  },
} as unknown as Migration;

const prepared: Migration = {
  ...scanned,
  id: "mig_01k00000000000000000000003",
  status: {
    phase: "ready",
    stage: "imported",
    inventory: { source: { product: "cwp" }, accounts: [] },
    plan: { accounts: [{ source: "acme", slug: "acme", items: 12, account: "acct_1" }] },
    transfers: [
      {
        item: "site:example.com",
        data: "files",
        method: "rsync",
        sizeBytes: 4096,
        syncedAt: "2026-10-26T10:30:00Z",
      },
    ],
    imports: [
      {
        changeSet: "chg_1",
        at: "2026-10-26T11:00:00Z",
        accounts: { acme: "acct_1" },
        state: "loaded",
      },
    ],
    cutover: {
      preparedAt: "2026-10-26T12:00:00Z",
      ttl: 120,
      lowerByHand: ["example.com", "shop.example.com"],
    },
  },
} as unknown as Migration;

const switched: Migration = {
  ...prepared,
  id: "mig_01k00000000000000000000004",
  status: {
    ...prepared.status,
    stage: "cutover",
    cutoverAt: "2026-10-27T09:00:00Z",
    cutover: {
      preparedAt: "2026-10-26T12:00:00Z",
      ttl: 120,
      lowerByHand: ["example.com"],
      nameservers: ["ns1.example.net"],
      manual: [{ name: "mail.example.com", type: "A", value: "203.0.113.80", ttl: 120 }],
      missing: [{ name: "shop.example.org", type: "A", value: "203.0.113.80", ttl: 120 }],
      remove: [{ name: "example.com", type: "AAAA", value: "2001:db8::24" }],
    },
  },
} as unknown as Migration;

// A home server, whose shares and virtual machines are its own, with no
// accounts to hold them.
const tower: Migration = {
  ...scanned,
  id: "mig_01k00000000000000000000006",
  spec: {
    name: "Tower",
    source: "unraid",
    settings: { ssh: { host: "tower.example.net", user: "root", hostKey: "SHA256:abc" } },
  },
  status: {
    phase: "ready",
    stage: "synced",
    inventory: {
      source: { product: "unraid" },
      accounts: [],
      items: [
        { key: "share:photos", type: "share", title: "photos" },
        { key: "vm:Debian", type: "vm", title: "Debian" },
      ],
    },
    plan: { accounts: [], server: ["share:photos", "vm:Debian"] },
  },
} as unknown as Migration;

// The home server imported, its VM behind NAT, as the plan said it would be.
const towerImported: Migration = {
  ...tower,
  id: "mig_01k00000000000000000000007",
  status: {
    ...tower.status,
    stage: "imported",
    plan: {
      accounts: [],
      server: ["share:photos", "vm:Debian"],
      warnings: [
        {
          code: "vm_lan_nat",
          severity: "warning",
          item: "vm:Debian",
          params: { vm: "Debian" },
          message: "Debian comes over behind NAT",
        },
      ],
    },
    imports: [
      {
        changeSet: "chg_2",
        at: "2026-10-26T11:00:00Z",
        accounts: {},
        serverItems: ["share:photos", "vm:Debian"],
        state: "loaded",
        notes: [
          {
            key: "vm:Debian",
            code: "vm_lan_nat",
            params: { machine: "debian", cards: "eth0, eth1" },
            message: "debian's cards eth0, eth1 are behind NAT",
          },
          { key: "share:photos", code: "elsewhere", message: "photos came over as it could" },
        ],
      },
    ],
  },
} as unknown as Migration;

/** Waits for the preview of a change to say which migration it changes, as it does once it shows. */
async function previewed(id: string) {
  const dialog = await screen.findByRole("dialog");
  expect(await within(dialog).findByText(id)).toBeInTheDocument();
}

function panel() {
  const sent: { method: string; path: string; body: unknown }[] = [];
  const preview = (id: string) =>
    json({
      id: "chg_preview",
      title: "Change the mapping",
      actor: { type: "user", name: "admin", source: "ui" },
      changes: [{ op: "update", kind: "migration.migration", id, source: { type: "request" } }],
      effects: [],
      risk: "low",
      estimate: { downloadBytes: 0, diskBytes: 0, memoryBytes: 0 },
      state: "planned",
      dryRun: true,
      createdAt: "2026-10-26T12:00:00Z",
    });
  const api = fakeApi({
    [`GET /api/v1/migration/migrations/${mapped.id}`]: () => json(mapped),
    [`GET /api/v1/migration/migrations/${prepared.id}`]: () => json(prepared),
    [`GET /api/v1/migration/migrations/${switched.id}`]: () => json(switched),
    [`PUT /api/v1/migration/migrations/${mapped.id}`]: async (request) => {
      sent.push({
        method: "PUT",
        path: new URL(request.url).pathname + new URL(request.url).search,
        body: await request.json(),
      });
      return preview(mapped.id);
    },
    [`GET /api/v1/migration/migrations/${tower.id}`]: () => json(tower),
    [`GET /api/v1/migration/migrations/${towerImported.id}`]: () => json(towerImported),
    [`PUT /api/v1/migration/migrations/${tower.id}`]: async (request) => {
      sent.push({
        method: "PUT",
        path: new URL(request.url).pathname + new URL(request.url).search,
        body: await request.json(),
      });
      return preview(tower.id);
    },
    "GET /api/v1/kinds": () => json({ kinds: [migrationKind] }),
    "GET /api/v1/kinds/migration.migration": () => json(migrationKind),
    "GET /api/v1/migration/migrations": () => json({ items: [scanned] }),
    [`GET /api/v1/migration/migrations/${scanned.id}`]: () => json(scanned),
    "GET /api/v1/migration/sources": () =>
      json({
        sources: [
          {
            name: "acmepanel",
            title: "Acme Panel",
            description: "Sites and mail from an Acme Panel server.",
            reach: "addon",
            reaches: ["addon"],
            owner: "acmepanel-import",
          },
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
          {
            name: "hestiacp",
            title: "HestiaCP or VestaCP",
            description: "Read from a backup.",
            reach: "upload",
            reaches: ["upload", "download"],
          },
          {
            name: "plesk",
            title: "Plesk",
            description: "Subscriptions from a Plesk server.",
            reach: "ssh",
            reaches: ["ssh"],
          },
        ],
      }),
    "POST /api/v1/migration/migrations": async (request) => {
      sent.push({
        method: "POST",
        path: new URL(request.url).pathname,
        body: await request.json(),
      });
      return json({}, 422);
    },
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
    [`GET /api/v1/migration/migrations/${copied.id}`]: () => json(copied),
    [`GET /api/v1/migration/migrations/${homeImported.id}`]: () => json(homeImported),
    [`GET /api/v1/migration/migrations/${homeStopped.id}`]: () => json(homeStopped),
    ...Object.fromEntries(
      ["finish", "rollback"].map((action) => [
        `POST /api/v1/migration/migrations/${homeImported.id}/actions/${action}`,
        (request: Request) => {
          sent.push({ method: "POST", path: new URL(request.url).pathname, body: null });
          return preview(homeImported.id);
        },
      ]),
    ),
    "POST /api/v1/jobs/job_2/retry": (request) => {
      sent.push({ method: "POST", path: new URL(request.url).pathname, body: null });
      return json({ id: "job_3", title: "Put the imported data in place", state: "queued" }, 202);
    },
  });
  return { api, sent };
}

// The home server once its share is copied.
const copied: Migration = {
  ...tower,
  id: "mig_01k000000000000000000000c7",
  status: {
    ...tower.status,
    transfers: [
      {
        item: "share:photos",
        data: "files",
        method: "rsync",
        sizeBytes: 54,
        copied: 3,
        readAs: "nobody",
        unreadable: 1,
        ownersKept: 2,
        syncedAt: "2026-10-26T10:30:00Z",
      },
    ],
  },
} as unknown as Migration;

// The home server once its share and VM are imported, with no accounts.
const homeImported: Migration = {
  ...tower,
  id: "mig_01k000000000000000000000c8",
  status: {
    ...tower.status,
    stage: "imported",
    plan: { accounts: [], server: ["share:photos", "vm:Debian"], sizeBytes: 54_000_000 },
    adopted: [{ name: "array", pool: "pool_1" }],
    transfers: [
      {
        item: "share:photos",
        data: "files",
        method: "adopt",
        inPlace: "/mnt/racksail/array/photos",
        sizeBytes: 54,
        files: 3,
        syncedAt: "2026-10-26T10:30:00Z",
      },
      {
        item: "pool:array",
        data: "disks",
        method: "adopt",
        inPlace: "/mnt/racksail/array",
        syncedAt: "2026-10-26T10:30:00Z",
      },
    ],
    imports: [
      {
        changeSet: "chg_3",
        at: "2026-10-26T11:00:00Z",
        accounts: {},
        serverItems: ["share:photos", "vm:Debian"],
        state: "loaded",
      },
    ],
  },
} as unknown as Migration;

// The home server whose import stopped part way.
const homeStopped: Migration = {
  ...homeImported,
  id: "mig_01k000000000000000000000c9",
  status: {
    ...homeImported.status,
    stage: "synced",
    failed: "The import stopped part way: the disk is full.",
    imports: [
      {
        changeSet: "chg_4",
        job: "job_2",
        at: "2026-10-26T11:00:00Z",
        accounts: {},
        serverItems: ["share:photos", "vm:Debian"],
        state: "failed",
        error: "The import stopped part way: the disk is full.",
      },
    ],
  },
} as unknown as Migration;

const MiB = 1 << 20;

const fromArchive: Migration = {
  ...scanned,
  id: "mig_01k00000000000000000000005",
  spec: {
    name: "Old panel's backup",
    source: "examplepanel",
    settings: {
      reach: "upload",
      upload: { name: "backup-acme.tar.gz", sizeBytes: 9 * MiB },
      options: { account: "acme" },
    },
  },
  status: { phase: "ready", stage: "new" },
} as unknown as Migration;

/**
 * A panel with a source read from an archive, uploaded or fetched, which
 * takes settings of its own, and a migration of it whose archive is partly
 * uploaded.
 */
function archivePanel(parts: number[] = [0]) {
  const sent: { method: string; path: string; body: unknown }[] = [];
  const have = new Set(parts);
  const upload = () => {
    const bytes = [...have].reduce((sum, i) => sum + (i === 0 ? 8 * MiB : MiB), 0);
    return json({
      sizeBytes: 9 * MiB,
      chunkBytes: 8 * MiB,
      parts: [...have].sort(),
      bytes,
      complete: have.size === 2,
    });
  };
  const piece = (index: number) => async (request: Request) => {
    sent.push({
      method: "PUT",
      path: new URL(request.url).pathname,
      body: (await request.arrayBuffer()).byteLength,
    });
    have.add(index);
    return upload();
  };
  const at = `/api/v1/migration/migrations/${fromArchive.id}`;
  const api = fakeApi({
    "GET /api/v1/kinds": () => json({ kinds: [migrationKind] }),
    "GET /api/v1/kinds/migration.migration": () => json(migrationKind),
    "GET /api/v1/changesets": () => json({ changeSets: [] }),
    "GET /api/v1/migration/sources": () =>
      json({
        sources: [
          {
            name: "cwp",
            title: "CentOS Web Panel",
            description: "Read over SSH as root.",
            reach: "ssh",
            reaches: ["ssh"],
          },
          {
            name: "examplepanel",
            title: "Example Panel",
            description: "Accounts from Example Panel's backups.",
            reach: "upload",
            reaches: ["upload", "download"],
            fields: [
              { name: "account", title: "Account", required: true },
              { name: "passphrase", title: "Backup passphrase", secret: true },
              { name: "region", title: "Region", reaches: ["download"] },
            ],
          },
          {
            name: "diskpanel",
            title: "Disk Panel",
            description: "Accounts from a Disk Panel server's disk, or its API.",
            reach: "mounted",
            reaches: ["mounted", "api"],
          },
        ],
      }),
    "POST /api/v1/migration/migrations": async (request) => {
      sent.push({
        method: "POST",
        path: new URL(request.url).pathname + new URL(request.url).search,
        body: await request.json(),
      });
      return json({}, 422);
    },
    [`GET ${at}`]: () => json(fromArchive),
    [`GET ${at}/upload`]: upload,
    [`PUT ${at}/upload/chunks/0`]: piece(0),
    [`PUT ${at}/upload/chunks/1`]: piece(1),
  });
  return { api, sent };
}

describe("the module's catalogs", () => {
  it("are valid messages under the module's id, with no id in two", () => {
    for (const catalog of [english, rest, screens]) {
      for (const [id, text] of Object.entries(catalog)) {
        expect(id.startsWith("migration."), id).toBe(true);
        expect(() => parse(text, { requiresOtherClause: true }), id).not.toThrow();
      }
    }
    for (const [id, text] of Object.entries(errors)) {
      expect(id.startsWith("error.migration."), id).toBe(true);
      expect(() => parse(text, { requiresOtherClause: true }), id).not.toThrow();
    }
    const ids = [english, rest, screens, errors].flatMap((c) => Object.keys(c));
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
    const imported = {
      stage: "imported",
      inventory: { accounts: [{ name: "a" }] },
      plan: { accounts: [{ source: "a", items: 1 }] },
      imports: [{ accounts: { a: "acct_1" }, state: "loaded" }],
    };
    expect(at(imported)).toBe("prepare");
    expect(
      at({
        ...imported,
        cutover: { preparedAt: "2026-10-26T10:00:00Z", ttlLoweredAt: "2026-10-26T10:00:00Z" },
      }),
    ).toBe("cutover");
    // Prepared without changing the old server's zones, the TTLs are
    // lowered by hand, and the switch comes next all the same.
    expect(
      at({
        ...imported,
        cutover: { preparedAt: "2026-10-26T10:00:00Z", lowerByHand: ["example.com"] },
      }),
    ).toBe("cutover");
    // An import that stopped part way is tried again before anything else.
    expect(
      at({
        ...imported,
        stage: "synced",
        imports: [{ accounts: { a: "acct_1" }, state: "failed" }],
      }),
    ).toBe("retry");
    // A home server's own items, with no accounts, are imported too, once,
    // and with no domains to switch, the migration finishes then.
    const server = {
      stage: "synced",
      inventory: { accounts: [] },
      plan: { server: ["share:photos", "vm:Debian"] },
    };
    expect(at(server)).toBe("import");
    expect(
      at({
        ...server,
        stage: "imported",
        imports: [{ accounts: {}, serverItems: ["share:photos", "vm:Debian"], state: "loaded" }],
      }),
    ).toBe("finish");
    expect(
      at({
        ...server,
        stage: "imported",
        imports: [{ accounts: {}, serverItems: ["share:photos"], state: "loaded" }],
      }),
    ).toBe("import");
    expect(
      at({
        ...server,
        stage: "imported",
        imports: [{ accounts: {}, serverItems: ["share:photos"], state: "rolled_back" }],
      }),
    ).toBe("import");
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
      screen.getByText("Nothing on this server imports DNS zones yet, so they stay behind."),
    ).toBeInTheDocument();
    expect(screen.getByText(/password hash isn't one Racksail knows/)).toBeInTheDocument();
    // A warning's runtime is in the person's words.
    expect(
      screen.getByText(
        "app.example.com's .htaccess files say things only Apache does, which a Node.js site here doesn't read.",
      ),
    ).toBeInTheDocument();
    // What can't be copied, and why, in the person's words; a reason the
    // screens don't know is the server's.
    expect(
      screen.getByText(
        "far.example.org (Files) stays behind, since it can't be copied from the mounted directory here: disk3 is neither a place on one of the source's pools nor a directory mounted here.",
      ),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        "shop (Database dump) stays behind, since it can't be teleport here: it is far away.",
      ),
    ).toBeInTheDocument();
    // What an importer would leave out, with its reason.
    expect(
      screen.getByText(
        "*/5 * * * * php report.php | mail jo@example.com doesn't come over: scheduled jobs run without a shell.",
      ),
    ).toBeInTheDocument();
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
    // The sources Racksail comes with are in the person's words, and an
    // add-on's as it says them.
    expect(
      await screen.findByText(screens["migration.source.cwp.description"]),
    ).toBeInTheDocument();
    expect(screen.queryByText("Read over SSH as root.")).not.toBeInTheDocument();
    expect(screen.getByText(screens["migration.source.hestiacp.description"])).toBeInTheDocument();
    expect(screen.queryByText("Read from a backup.")).not.toBeInTheDocument();
    expect(screen.getByText(screens["migration.source.ssh.title"])).toBeInTheDocument();
    expect(screen.getByText(screens["migration.source.plesk.description"])).toBeInTheDocument();
    expect(screen.queryByText("Subscriptions from a Plesk server.")).not.toBeInTheDocument();
    expect(screen.getByText("Sites and mail from an Acme Panel server.")).toBeInTheDocument();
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

  it("start an add-on's importer with its own settings, over SSH or not", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel();
    renderShell({
      modules: [migration],
      messages,
      path: "/migration/new",
      api,
      states: { migration: "on" },
    });
    await user.click(await screen.findByText("Acme Panel"));
    const overSSH = screen.getByRole("checkbox", {
      name: /The importer reads the server over SSH/,
    });
    expect(overSSH).toBeChecked();
    expect(screen.getByRole("textbox", { name: /Server/ })).toBeInTheDocument();
    await user.click(overSSH);
    expect(screen.queryByRole("textbox", { name: /Server/ })).not.toBeInTheDocument();
    const create = screen.getByRole("button", { name: "Create the migration" });
    await user.click(screen.getByRole("button", { name: "Add a setting" }));
    await user.type(screen.getByRole("textbox", { name: "Name of setting 1" }), "Account Name");
    expect(
      screen.getByText("Use a small letter, then letters and digits, 32 at most."),
    ).toBeInTheDocument();
    expect(create).toBeDisabled();
    await user.clear(screen.getByRole("textbox", { name: "Name of setting 1" }));
    await user.type(screen.getByRole("textbox", { name: "Name of setting 1" }), "account");
    await user.type(screen.getByRole("textbox", { name: "Value of setting 1" }), "acme");
    await user.click(screen.getByRole("button", { name: "Add a setting" }));
    await user.type(screen.getByRole("textbox", { name: "Name of setting 2" }), "token");
    // A setting named as a secret is typed as one.
    const token = screen.getByLabelText(/Value of setting 2/);
    expect(token).toHaveAttribute("type", "password");
    await user.type(token, "panel-t0ken");
    expect(create).toBeEnabled();
    await user.click(create);
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.body).toEqual({
      spec: {
        name: "From acmepanel",
        source: "acmepanel",
        settings: { options: { account: "acme" } },
      },
      scope: { level: "server" },
      secrets: { "settings.options.token": "panel-t0ken" },
    });
  });

  it("start from Plesk over SSH, as a source Racksail comes with", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel();
    renderShell({
      modules: [migration],
      messages,
      path: "/migration/new",
      api,
      states: { migration: "on" },
    });
    await user.click(await screen.findByText(screens["migration.source.plesk.title"]));
    // It is read over SSH as root, with the host key confirmed, rather
    // than with settings an add-on describes.
    expect(
      screen.queryByRole("checkbox", { name: /The importer reads the server over SSH/ }),
    ).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add a setting" })).not.toBeInTheDocument();
    await user.type(screen.getByRole("textbox", { name: /Server/ }), "plesk.example.net");
    await user.type(screen.getByLabelText(/Password/, { selector: "input" }), "secret");
    const create = screen.getByRole("button", { name: "Create the migration" });
    expect(create).toBeDisabled();
    await user.click(screen.getByRole("button", { name: /Look up its host key/ }));
    expect(await screen.findByText("SHA256:fingerprint")).toBeInTheDocument();
    expect(sent[0]?.body).toEqual({ host: "plesk.example.net" });
    await user.click(
      screen.getByRole("checkbox", { name: "The fingerprint matches what the server shows" }),
    );
    expect(create).toBeEnabled();
    await user.click(create);
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]?.body).toMatchObject({
      spec: {
        source: "plesk",
        settings: { ssh: { host: "plesk.example.net", hostKey: "SHA256:fingerprint" } },
      },
    });
  });

  it("start from an uploaded archive, with the source's own settings and secrets", async () => {
    // A file the picker would leave out, for what the form says of it.
    const user = userEvent.setup({ applyAccept: false });
    const { api, sent } = archivePanel();
    const { container } = renderShell({
      modules: [migration],
      messages,
      path: "/migration/new",
      api,
      states: { migration: "on" },
    });
    await screen.findByRole("heading", { level: 1, name: "Start a migration" });
    await user.click(await screen.findByText("Example Panel"));
    // The source is reached in two ways, its first chosen.
    const reach = screen.getByRole("radiogroup", { name: "How this server reaches it" });
    expect(within(reach).getByRole("radio", { name: /From an archive you upload/ })).toBeChecked();
    expect(screen.queryByRole("button", { name: /Look up its host key/ })).not.toBeInTheDocument();
    // A field for the other reach isn't asked for.
    expect(screen.queryByRole("textbox", { name: /Region/ })).not.toBeInTheDocument();
    const create = screen.getByRole("button", { name: "Create the migration" });
    const input = container.querySelector('input[type="file"]') as HTMLInputElement;
    await user.upload(input, new File(["not much"], "notes.txt"));
    expect(
      screen.getByText("Choose a .tar, .tar.gz, .tgz, .tar.zst or .zip file of up to 1 TiB."),
    ).toBeInTheDocument();
    await user.upload(input, new File(["a backup"], "backup acme.tar.gz"));
    expect(create).toBeDisabled();
    await user.type(screen.getByRole("textbox", { name: /Account/ }), "acme");
    await user.type(screen.getByLabelText(/Backup passphrase/), "open sesame");
    expect(create).toBeEnabled();
    await user.click(create);
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.path).toContain("dryRun=true");
    // The passphrase goes as a secret, never in the settings.
    expect(sent[0]?.body).toEqual({
      spec: {
        name: "From backup acme.tar.gz",
        source: "examplepanel",
        settings: {
          reach: "upload",
          upload: { name: "backup acme.tar.gz", sizeBytes: 8 },
          options: { account: "acme" },
        },
      },
      scope: { level: "server" },
      secrets: { "settings.options.passphrase": "open sesame" },
    });
  });

  it("start from an archive fetched over HTTPS, its token kept as a secret", async () => {
    const user = userEvent.setup();
    const { api, sent } = archivePanel();
    renderShell({
      modules: [migration],
      // A field of a source Racksail comes with is in the person's words
      // when the catalog has them.
      messages: { ...messages, "migration.source.examplepanel.field.region.title": "Data centre" },
      path: "/migration/new",
      api,
      states: { migration: "on" },
    });
    await user.click(await screen.findByText("Example Panel"));
    await user.click(screen.getByRole("radio", { name: /From an archive over HTTPS/ }));
    const url = screen.getByRole("textbox", { name: /Address/ });
    await user.type(url, "http://old.example.com/full.tar.gz");
    expect(
      screen.getByText("Use an https address without a user, a password or a fragment in it."),
    ).toBeInTheDocument();
    await user.clear(url);
    await user.type(url, "https://old.example.com/full.tar.gz");
    await user.type(screen.getByLabelText(/Token/), "s3cret-token");
    await user.type(screen.getByRole("textbox", { name: /Account/ }), "acme");
    expect(screen.queryByRole("textbox", { name: /Region/ })).not.toBeInTheDocument();
    await user.type(screen.getByRole("textbox", { name: /Data centre/ }), "eu");
    await user.click(screen.getByRole("button", { name: "Create the migration" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.body).toEqual({
      spec: {
        name: "From old.example.com",
        source: "examplepanel",
        settings: {
          reach: "download",
          download: { url: "https://old.example.com/full.tar.gz" },
          options: { account: "acme", region: "eu" },
        },
      },
      scope: { level: "server" },
      secrets: { "settings.download.token": "s3cret-token" },
    });
  });

  it("start from a mounted directory, or an API with its token", async () => {
    const user = userEvent.setup();
    const { api, sent } = archivePanel();
    renderShell({
      modules: [migration],
      messages,
      path: "/migration/new",
      api,
      states: { migration: "on" },
    });
    await user.click(await screen.findByText("Disk Panel"));
    const create = screen.getByRole("button", { name: "Create the migration" });
    await user.click(screen.getByRole("radio", { name: /Through its HTTPS API/ }));
    await user.type(screen.getByRole("textbox", { name: /Address/ }), "https://o.example/");
    // An API isn't asked without its token.
    expect(create).toBeDisabled();
    await user.click(screen.getByRole("radio", { name: /From a mounted directory/ }));
    const dir = screen.getByRole("textbox", { name: /Directory/ });
    await user.type(dir, "/srv/old");
    expect(screen.getByText("Use a directory below /mnt or /media.")).toBeInTheDocument();
    expect(create).toBeDisabled();
    await user.clear(dir);
    await user.type(dir, "/mnt/old");
    await user.click(create);
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.body).toEqual({
      spec: {
        name: "From /mnt/old",
        source: "diskpanel",
        settings: { reach: "mounted", mounted: { path: "/mnt/old" } },
      },
      scope: { level: "server" },
    });
  });

  it("start an Unraid migration with its settings in the person's words", async () => {
    const user = userEvent.setup();
    const sent: unknown[] = [];
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds: [migrationKind] }),
      "GET /api/v1/kinds/migration.migration": () => json(migrationKind),
      "GET /api/v1/changesets": () => json({ changeSets: [] }),
      "GET /api/v1/migration/sources": () =>
        json({
          sources: [
            {
              name: "unraid",
              title: "Unraid",
              description: "An Unraid server, as the server says it.",
              reach: "mounted",
              reaches: ["mounted", "ssh"],
              fields: [
                {
                  name: "disks",
                  title: "The old disks",
                  choices: ["keep", "copy"],
                  reaches: ["mounted"],
                },
                { name: "parity", title: "Disks for the new parity", reaches: ["mounted"] },
                {
                  name: "key",
                  title: "Encryption key",
                  secret: true,
                  multiline: true,
                  reaches: ["mounted"],
                },
              ],
            },
          ],
        }),
      "POST /api/v1/migration/migrations": async (request) => {
        sent.push(await request.json());
        return json({}, 422);
      },
    });
    renderShell({
      modules: [migration],
      messages,
      path: "/migration/new",
      api,
      states: { migration: "on" },
    });
    await user.click(await screen.findByText(screens["migration.source.unraid.title"]));
    expect(screen.getByText(screens["migration.source.unraid.description"])).toBeInTheDocument();
    expect(screen.queryByText("An Unraid server, as the server says it.")).not.toBeInTheDocument();
    // It is read from its flash drive, whose commands are in the guide.
    expect(screen.getByRole("link", { name: "Read the guide: Unraid" })).toHaveAttribute(
      "href",
      expect.stringMatching(/\/migration\/unraid\/$/),
    );
    expect(
      screen.getByRole("radio", {
        name: new RegExp(screens["migration.source.unraid.reach.mounted.title"]),
      }),
    ).toBeChecked();
    expect(screen.getByRole("textbox", { name: /Directory/ })).toHaveAttribute(
      "placeholder",
      "/mnt/unraid",
    );
    // Its fields and their choices are in the person's words as well.
    expect(
      screen.getByText(screens["migration.source.unraid.field.parity.description"]),
    ).toBeInTheDocument();
    await user.type(screen.getByRole("textbox", { name: /Directory/ }), "/mnt/flash");
    await user.click(screen.getByRole("combobox", { name: /The old disks/ }));
    expect(
      await screen.findByRole("option", {
        name: screens["migration.source.unraid.field.disks.choice.keep"],
      }),
    ).toBeInTheDocument();
    await user.click(
      screen.getByRole("option", {
        name: screens["migration.source.unraid.field.disks.choice.copy"],
      }),
    );
    await user.click(screen.getByRole("button", { name: "Create the migration" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toEqual({
      spec: {
        name: "From /mnt/flash",
        source: "unraid",
        settings: {
          reach: "mounted",
          mounted: { path: "/mnt/flash" },
          options: { disks: "copy" },
        },
      },
      scope: { level: "server" },
    });
  });

  it("carry an archive's upload on with the pieces the server doesn't have", async () => {
    const user = userEvent.setup();
    const { api, sent } = archivePanel();
    const { container } = renderShell({
      modules: [migration],
      messages,
      path: `/migration/${fromArchive.id}`,
      api,
      states: { migration: "on" },
    });
    await screen.findByRole("heading", { level: 1, name: "Old panel's backup" });
    expect(screen.getByText("From backup-acme.tar.gz")).toBeInTheDocument();
    expect(await screen.findByText("8 MiB of 9 MiB")).toBeInTheDocument();
    // The scan waits for the whole archive.
    expect(screen.getByRole("button", { name: "Scan the source" })).toBeDisabled();
    const input = container.querySelector('input[type="file"]') as HTMLInputElement;
    await user.upload(input, new File([new Uint8Array(3)], "other.tar.gz"));
    expect(
      screen.getByText(/This file has 3 B, and the archive this migration reads has 9 MiB/),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Carry on" })).toBeDisabled();
    await user.upload(input, fileToSend(new Uint8Array(9 * MiB), "backup-acme.tar.gz"));
    await user.click(screen.getByRole("button", { name: "Carry on" }));
    expect(await screen.findByText("Every piece is here.")).toBeInTheDocument();
    // The scan goes by the upload as the server has it, not by the status
    // the migration loaded with.
    expect(screen.getByRole("button", { name: "Scan the source" })).toBeEnabled();
    expect(sent).toEqual([
      {
        method: "PUT",
        path: `/api/v1/migration/migrations/${fromArchive.id}/upload/chunks/1`,
        body: MiB,
      },
    ]);
  });

  it("send the archive chosen when the migration was made, once its screen shows", async () => {
    const { api, sent } = archivePanel([]);
    keepArchive(fromArchive.id, fileToSend(new Uint8Array(9 * MiB), "backup-acme.tar.gz"));
    renderShell({
      modules: [migration],
      messages,
      path: `/migration/${fromArchive.id}`,
      api,
      states: { migration: "on" },
    });
    expect(await screen.findByText("Every piece is here.")).toBeInTheDocument();
    expect(sent.map((s) => s.body).sort()).toEqual([MiB, 8 * MiB]);
    expect(keptArchive(fromArchive.id)).toBeUndefined();
  });

  it("map any directory of a server that is no panel, with its names, databases and passwords", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel();
    renderShell({
      modules: [migration],
      messages,
      path: `/migration/${mapped.id}`,
      api,
      states: { migration: "on" },
    });
    await screen.findByRole("heading", { level: 1, name: "Old VPS" });
    await user.click(screen.getByRole("tab", { name: "Mapping" }));
    const jo = await screen.findByRole("group", { name: "jo@example.com" });
    expect(within(jo).getByLabelText("Password")).toHaveAttribute(
      "placeholder",
      "Kept; type to replace it",
    );
    await user.type(screen.getByRole("textbox", { name: /Add a directory/ }), "/home/acme/shop");
    await user.click(screen.getByRole("button", { name: "Add" }));
    const shop = screen.getByRole("group", { name: "/home/acme/shop" });
    await user.type(within(shop).getByRole("textbox", { name: "Domain" }), "shop.example.com");
    await user.type(
      within(shop).getByRole("textbox", { name: /Other names/ }),
      "www.shop.example.com",
    );
    await user.type(within(shop).getByRole("textbox", { name: /Leave out/ }), "cache/");
    // A directory the scan found is read as its owner unless people choose
    // another user; one added by hand names its own.
    const blog = screen.getByRole("group", { name: "/var/www/blog" });
    await user.click(within(blog).getByRole("checkbox", { name: "/var/www/blog" }));
    expect(within(blog).getByRole("textbox", { name: /Read as/ })).toHaveAttribute(
      "placeholder",
      "www-data",
    );
    await user.type(within(shop).getByRole("textbox", { name: /Read as/ }), "acme");
    const shared = screen.getByRole("group", { name: "/srv/shared" });
    await user.click(within(shared).getByRole("checkbox", { name: "/srv/shared" }));
    expect(
      within(shared).getByText(/Users other than root may change \/srv, so it doesn't come over/),
    ).toBeInTheDocument();
    await user.click(within(shared).getByRole("checkbox", { name: "/srv/shared" }));
    await user.click(screen.getByRole("checkbox", { name: /^shop \(mariadb/ }));
    await user.click(within(shop).getByRole("checkbox", { name: "shop" }));
    await user.click(screen.getByRole("button", { name: "Add a mailbox" }));
    const fresh = screen.getByRole("group", { name: "New mailbox" });
    await user.type(within(fresh).getByRole("textbox", { name: "Address" }), "sales@example.com");
    await user.type(within(fresh).getByLabelText("Password"), "s3cret");
    await user.click(screen.getByRole("button", { name: "Save the mapping" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    const body = sent[0]?.body as {
      spec: { mapping: Record<string, unknown> };
      secrets?: Record<string, string>;
    };
    expect(sent[0]?.path).toContain("dryRun=true");
    expect(body.spec.mapping).toEqual({
      account: "acme",
      sites: [
        { path: "/var/www/blog", domain: "blog.example.org", runtime: "static" },
        {
          path: "/home/acme/shop",
          domain: "shop.example.com",
          runtime: "php",
          aliases: ["www.shop.example.com"],
          databases: ["shop"],
          exclude: ["cache/"],
          user: "acme",
        },
      ],
      databases: [{ engine: "mariadb", name: "shop" }],
      mailboxes: [{ address: "jo@example.com" }, { address: "sales@example.com" }],
    });
    // Only the password typed now goes; the migration keeps jo's.
    expect(body.secrets).toEqual({
      "settings.mail.passwords": JSON.stringify({ "sales@example.com": "s3cret" }),
    });
    await previewed(mapped.id);
  });

  it("cap how fast copies read from the old server", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel();
    renderShell({
      modules: [migration],
      messages,
      path: `/migration/${mapped.id}`,
      api,
      states: { migration: "on" },
    });
    await screen.findByRole("heading", { level: 1, name: "Old VPS" });
    await user.click(screen.getByRole("tab", { name: "Copies" }));
    const cap = await screen.findByRole("textbox", { name: /Bandwidth cap/ });
    // Who a copy read as, and what that user couldn't read, which stayed.
    expect(screen.getByText("Read as www-data")).toBeInTheDocument();
    expect(screen.getByText("2 files www-data couldn't read stayed behind")).toBeInTheDocument();
    // The owners a copy kept, and those this server keeps for itself.
    expect(
      screen.getByText("3 files and folders have the owners they have on the old server"),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        "2 files and folders are the migration user's, as this server keeps their owners for itself: 990:990 and 99:27",
      ),
    ).toBeInTheDocument();
    expect(cap).toHaveAttribute("placeholder", "No cap");
    await user.type(cap, "2048");
    await user.click(screen.getByRole("button", { name: "Save the cap" }));
    await waitFor(() => expect(sent).toHaveLength(1));

    const body = sent[0]?.body as { spec: { bandwidthKiB?: number; name: string } };
    expect(sent[0]?.path).toContain("dryRun=true");
    expect(body.spec.bandwidthKiB).toBe(2048);
    expect(body.spec.name).toBe("Old VPS");
    await previewed(mapped.id);
  });

  it("show a home server's plan and import by the server's own items, with no accounts", async () => {
    const user = userEvent.setup();
    const { api } = panel();
    renderShell({
      modules: [migration],
      messages,
      path: `/migration/${homeImported.id}`,
      api,
      states: { migration: "on" },
    });
    await screen.findByRole("heading", { level: 1, name: "Tower" });
    const plan = screen.getByRole("tabpanel", { name: "Plan" });
    expect(within(plan).queryByRole("heading", { name: "Accounts" })).not.toBeInTheDocument();
    expect(within(plan).queryByRole("table")).not.toBeInTheDocument();
    // What comes over says how much it is, as the accounts would.
    const comes = within(plan).getByRole("heading", { name: "What comes over" });
    expect(comes.closest("[data-slot=card]")).toHaveTextContent("54 MB of data comes over");
    await user.click(screen.getByRole("tab", { name: "Copies" }));
    const copies = screen.getByRole("tabpanel", { name: "Copies" });
    expect(within(copies).getByText("The server's own: 2 items")).toBeInTheDocument();
    expect(within(copies).queryByText(/accounts?$/)).not.toBeInTheDocument();
  });

  it("end a home server's migration with Finish, as it has no domains to switch", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel();
    renderShell({
      modules: [migration],
      messages,
      path: `/migration/${homeImported.id}`,
      api,
      states: { migration: "on" },
    });
    await screen.findByRole("heading", { level: 1, name: "Tower" });
    const steps = screen.getByRole("navigation", { name: "Where the migration is" });
    expect(
      within(steps)
        .getAllByRole("listitem")
        .map((li) => li.textContent),
    ).toEqual(["Source", "Scan", "Copy", "Import", "Finish"]);
    expect(screen.getAllByRole("tab").map((t) => t.textContent)).toEqual(["Plan", "Copies"]);
    // Its disks stay, so nothing was copied of what is on them.
    await user.click(screen.getByRole("tab", { name: "Copies" }));
    const rows = within(await screen.findByRole("table")).getAllByRole("row");
    expect(rows[1]).toHaveTextContent(/^photos shares ?Files, left in place ?54 B ?Oct/);
    expect(rows[2]).toHaveTextContent(/^pool:array ?Disks, left in place ?Oct/);
    await user.click(screen.getByRole("button", { name: "Roll back" }));
    const rollback = await screen.findByRole("dialog");
    expect(rollback).toHaveTextContent(
      "Rolling back removes the shares, share users, apps and virtual machines this migration imported. The old server's disks stay here with the files on them, as they are.",
    );
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await user.click(screen.getByRole("button", { name: "Finish" }));
    expect(await screen.findByRole("dialog")).toHaveTextContent(
      "What was imported stays, and so do the old server's disks with the files on them. Their pools stay read-only until you make each one writable on its page.",
    );
    await waitFor(() =>
      expect(sent.map((s) => s.path.split("/").at(-1))).toEqual(["rollback", "finish"]),
    );
  });

  it("try an import that stopped part way again", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel();
    renderShell({
      modules: [migration],
      messages,
      path: `/migration/${homeStopped.id}`,
      api,
      states: { migration: "on" },
    });
    await screen.findByRole("heading", { level: 1, name: "Tower" });
    expect(
      screen.getByText("The last job failed: The import stopped part way: the disk is full."),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Roll back" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^Import/ })).not.toBeInTheDocument();
    const again = screen.getByRole("button", { name: "Try the import again" });
    await user.click(again);
    await waitFor(() => expect(sent.map((s) => s.path)).toEqual(["/api/v1/jobs/job_2/retry"]));
    // Until the migration says which job is at it now.
    expect(again).toBeDisabled();
  });

  it("keep the words in each of a copy's cells apart", async () => {
    const user = userEvent.setup();
    const { api } = panel();
    renderShell({
      modules: [migration],
      messages,
      path: `/migration/${copied.id}`,
      api,
      states: { migration: "on" },
    });
    await screen.findByRole("heading", { level: 1, name: "Tower" });
    await user.click(screen.getByRole("tab", { name: "Copies" }));
    const table = await screen.findByRole("table");
    const cells = within(within(table).getAllByRole("row")[1] as HTMLElement).getAllByRole("cell");
    expect(cells[0]).toHaveTextContent(/^photos shares$/);
    expect(cells[1]).toHaveTextContent(/^Files, copied with rsync Read as nobody$/);
    expect(cells[2]).toHaveTextContent(/^54 B$/);
    expect(cells[3]).toHaveTextContent(
      /^3 1 file nobody couldn't read stayed behind 2 files and folders have the owners they have on the old server$/,
    );
  });

  it("leave a home server's own items behind when people untick them", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel();
    renderShell({
      modules: [migration],
      messages,
      path: `/migration/${tower.id}`,
      api,
      states: { migration: "on" },
    });
    await screen.findByRole("heading", { level: 1, name: "Tower" });
    // It has no accounts to import, only the server's own items.
    expect(screen.getByRole("button", { name: "Import what comes over" })).toBeInTheDocument();
    await user.click(screen.getByText("The server's own: 2 of 2"));
    await user.click(screen.getByRole("checkbox", { name: "Debian virtual machines" }));
    expect(screen.getByText("The server's own: 1 of 2")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Save the choices" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    const body = sent[0]?.body as { spec: { selection: { skip?: string[] } } };
    expect(sent[0]?.path).toContain("dryRun=true");
    expect(body.spec.selection.skip).toEqual(["vm:Debian"]);
    await previewed(tower.id);
  });

  it("say which VMs come over behind NAT, and what the import made otherwise", async () => {
    const user = userEvent.setup();
    const { api } = panel();
    renderShell({
      modules: [migration],
      messages,
      path: `/migration/${towerImported.id}`,
      api,
      states: { migration: "on" },
    });
    await screen.findByRole("heading", { level: 1, name: "Tower" });
    expect(
      screen.getByText(
        "Debian comes over behind NAT, since this server can't bridge onto its network until Racksail configures the interface it reaches it through. Configure that interface in the network settings before importing to keep it on the local network.",
      ),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("tab", { name: "Copies" }));
    const copies = screen.getByRole("tabpanel", { name: "Copies" });
    expect(
      within(copies).getByText(
        "Changed: Debian, debian's cards eth0, eth1 are behind NAT, since this server had no interface to bridge onto its network. Configure the interface it reaches its network through in the network settings, then put them back on the local network.",
      ),
    ).toBeInTheDocument();
    // A note the screens have no words for is the importer's English.
    expect(
      within(copies).getByText("Changed: photos, photos came over as it could"),
    ).toBeInTheDocument();
  });

  it("say where to lower the TTLs when the switch was prepared by hand", async () => {
    const { api } = panel();
    const user = userEvent.setup();
    renderShell({
      modules: [migration],
      messages,
      path: `/migration/${prepared.id}`,
      api,
      states: { migration: "on" },
    });
    await screen.findByRole("heading", { level: 1, name: "Old CWP" });
    expect(screen.getByRole("button", { name: "Switch to this server" })).toBeInTheDocument();
    await user.click(screen.getByRole("tab", { name: "Switch" }));
    expect(
      await screen.findByText("Lower these domains' TTLs where their DNS is hosted"),
    ).toBeInTheDocument();
    expect(screen.getByText(/to 120 seconds where it's hosted/)).toBeInTheDocument();
    expect(screen.getByText("shop.example.com")).toBeInTheDocument();
    expect(screen.queryByText(/came down/)).not.toBeInTheDocument();
  });

  it("list the records to change after the switch, wherever they are", async () => {
    const { api } = panel();
    const user = userEvent.setup();
    renderShell({
      modules: [migration],
      messages,
      path: `/migration/${switched.id}`,
      api,
      states: { migration: "on" },
    });
    await screen.findByRole("heading", { level: 1, name: "Old CWP" });
    await user.click(screen.getByRole("tab", { name: "Switch" }));
    expect(await screen.findByText("ns1.example.net")).toBeInTheDocument();
    for (const [title, name] of [
      ["Change these records where the domains' DNS is hosted", "mail.example.com"],
      ["Add these records to the zones this server serves", "shop.example.org"],
      ["Remove these records where the domains' DNS is hosted", "2001:db8::24"],
    ] as const) {
      const card = screen.getByText(title).closest("[data-slot=card]") as HTMLElement;
      expect(within(card).getByText(name)).toBeInTheDocument();
    }
    expect(
      screen.queryByText("Lower these domains' TTLs where their DNS is hosted"),
    ).not.toBeInTheDocument();
  });

  it("offer each action only to those who may take it", async () => {
    const { api } = panel();
    renderShell({
      modules: [migration],
      messages,
      path: `/migration/${prepared.id}`,
      api,
      states: { migration: "on" },
      can: (p) => p === "migration.migration.read" || p === "migration.migration.sync",
    });
    await screen.findByRole("heading", { level: 1, name: "Old CWP" });
    expect(screen.queryByRole("button", { name: "Switch to this server" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Roll back" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Copy again" })).toBeInTheDocument();
  });
});
