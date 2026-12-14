import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import type { Kind } from "@/app/screens/resources/kinds";
import { pseudoMessage } from "@/lib/pseudo";
import { untranslatedText } from "@/test/pseudo";
import { fakeApi, json, renderApp } from "@/test/render";

/*
 * The mail screens in the en-XA pseudo-locale, with data written in Greek,
 * so any Latin letter outside a message's brackets is text written into
 * the code rather than taken from a catalog.
 */

const x = (text: string) => pseudoMessage(text, "en-XA");

const at = "2026-10-15T09:00:00Z";
const account = { level: "account", id: "λογ_01" };
const domainName = "παράδειγμα.ελ";
const hostname = "ταχυδρομείο.παράδειγμα.ελ";
const address = `άννα@${domainName}`;

/** One of the module's kinds, its words in Greek as a module without translations gives them. */
function mailKind(name: string, plural: string, actions: string[] = []): Kind {
  return {
    name,
    module: "mail",
    title: "Είδος",
    plural,
    description: "Περιγραφή",
    prefix: name.split(".")[1] ?? "",
    scope: name === "mail.server" || name === "mail.webmail" ? "server" : "account",
    path: `/api/v1/mail/${plural}`,
    risks: { create: "low", update: "medium", delete: "high" },
    actions: actions.map((a) => ({
      name: a,
      title: "Ενέργεια",
      summary: "Ενέργεια",
      description: "Ενέργεια",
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
  mailKind("mail.server", "servers", [
    "flush_queue",
    "hold_messages",
    "release_messages",
    "delete_messages",
    "learn_messages",
    "send_test",
  ]),
  mailKind("mail.domain", "domains", ["rotate_dkim", "retire_dkim", "suspend", "unsuspend"]),
  mailKind("mail.mailbox", "mailboxes", [
    "suspend",
    "unsuspend",
    "release_quarantined",
    "delete_quarantined",
    "learn",
  ]),
  mailKind("mail.alias", "aliases"),
  mailKind("mail.autoresponder", "autoresponders"),
  mailKind("mail.filter", "filters"),
  mailKind("mail.app_password", "app-passwords"),
  mailKind("mail.import", "imports", ["run"]),
  mailKind("mail.webmail", "webmail"),
];

const described = { type: "string", description: "Περιγραφή" };

/** The server's settings as its schema describes them, the help in Greek as data. */
const serverKind = {
  ...kinds[0],
  ui: {
    groups: [
      { name: "Relay", fields: ["relay"] },
      { name: "Spam", fields: ["spam"] },
      { name: "Advanced", fields: ["reportDays"], advanced: true },
    ],
  },
  spec: {
    type: "object",
    additionalProperties: false,
    properties: {
      hostname: described,
      relay: {
        type: "object",
        description: "Περιγραφή",
        properties: { host: described, port: { type: "integer", description: "Περιγραφή" } },
      },
      spam: {
        type: "object",
        description: "Περιγραφή",
        properties: { greylisting: { type: "boolean", description: "Περιγραφή" } },
      },
      reportDays: { type: "integer", description: "Περιγραφή" },
    },
  },
} as Kind;

const webmailKind = {
  ...kinds[8],
  spec: {
    type: "object",
    additionalProperties: false,
    properties: {
      host: described,
      theme: { type: "string", enum: ["panel", "roundcube"], description: "Περιγραφή" },
      sessionHours: { type: "integer", description: "Περιγραφή" },
    },
  },
} as Kind;

/** The core's accounts, which mail domains belong to. */
const accountKind = {
  ...mailKind("core.account", "accounts"),
  module: "core",
  path: "/api/v1/core/accounts",
  scope: "account",
  ui: { titleField: "name" },
  spec: { type: "object", properties: { name: described } },
} as Kind;

const meta = { generation: 1, revision: 1, createdAt: at, updatedAt: at };

const domain = {
  id: "μτομ_01",
  kind: "mail.domain",
  scope: account,
  ...meta,
  spec: {
    name: domainName,
    catchAll: address,
    dmarc: { policy: "quarantine" },
    dkim: { selector: "επ1", rotatedAt: at },
    relay: { host: "αναμεταδότης.ελ" },
    sendPerHour: 300,
    defaultQuotaMB: 2048,
    outboundAddress: "203.0.113.25",
  },
  status: {
    phase: "ready",
    outbound: "203.0.113.26",
    outboundElsewhere: true,
    rotationDue: true,
    dkim: [{ selector: "επ1", algorithm: "rsa", state: "signing", record: "τιμή" }],
    records: [
      { name: domainName, type: "MX", value: `10 ${hostname}`, purpose: "mx", managed: true },
      {
        name: `_μτσ.${domainName}`,
        type: "TXT",
        value: "τιμή",
        purpose: "mta-sts",
        conflict: "Σύγκρουση",
      },
      { name: `ρυθμίσεις.${domainName}`, type: "CNAME", value: hostname, purpose: "client-setup" },
    ],
  },
};

const mailbox = {
  id: "μθκ_01",
  kind: "mail.mailbox",
  scope: account,
  ...meta,
  spec: {
    address,
    name: "Άννα",
    quotaMB: 1024,
    forwardTo: [`μαρία@${domainName}`, `νίκος@${domainName}`],
    keepCopy: "no",
    sendPerHour: 50,
    spam: { junkScore: 5, allowList: [`@${domainName}`] },
  },
  status: { phase: "ready", usedBytes: 52_428_800, quotaBytes: 1_073_741_824, lastLogin: at },
};

// A mailbox without an automatic reply, which a new one can be for.
const second = {
  ...mailbox,
  id: "μθκ_02",
  spec: { address: `μαρία@${domainName}` },
  status: { phase: "ready" },
};

const alias = {
  id: "ψευδ_01",
  kind: "mail.alias",
  scope: account,
  ...meta,
  spec: {
    address: `πωλήσεις@${domainName}`,
    destinations: [address, "κώστας@αλλού.ελ"],
    description: "Πωλήσεις",
  },
  status: { phase: "ready", forwarder: true },
};

const responder = {
  id: "αυτ_01",
  kind: "mail.autoresponder",
  scope: account,
  ...meta,
  spec: {
    mailbox: mailbox.id,
    subject: "Εκτός γραφείου",
    body: "Επιστρέφω τη Δευτέρα.",
    starts: "2026-10-16T08:00:00Z",
    ends: "2026-10-20T08:00:00Z",
    intervalDays: 3,
  },
  status: { phase: "ready" },
};

const filter = {
  id: "φιλ_01",
  kind: "mail.filter",
  scope: account,
  ...meta,
  spec: {
    mailbox: mailbox.id,
    name: "Ενημερωτικά",
    order: 10,
    rules: [
      { field: "from", match: "contains", value: "νέα@", action: "move", target: "Νέα" },
      { field: "header", header: "Λίστα", match: "is", value: "ναι", action: "flag", stop: true },
      { field: "size", match: "over", value: "5000", action: "reject", target: "Πολύ μεγάλο" },
    ],
  },
  status: { phase: "ready" },
};

const appPassword = {
  id: "εφα_01",
  kind: "mail.app_password",
  scope: account,
  ...meta,
  spec: { mailbox: mailbox.id, name: "Τηλέφωνο", services: ["imap", "smtp"], expires: at },
  status: { phase: "ready", lastUsed: at },
};

const mailImport = {
  id: "εισ_01",
  kind: "mail.import",
  scope: account,
  ...meta,
  spec: {
    mailbox: mailbox.id,
    source: "imap",
    imap: { host: "παλιό.ελ", username: "άννα" },
  },
  status: {
    phase: "ready",
    runs: 2,
    lastRun: at,
    copied: 120,
    skipped: 4,
    folders: [
      { name: "Εισερχόμενα", messages: 100, copied: 96, skipped: 4 },
      { name: "Πρόχειρα", messages: 24, copied: 24, error: "Αποτυχία" },
    ],
  },
};

const server = {
  id: "μδιακ_01",
  kind: "mail.server",
  scope: { level: "server" },
  ...meta,
  spec: {
    hostname,
    relay: { host: "αναμεταδότης.ελ", port: 587 },
    spam: {
      junkScore: 6,
      quarantineScore: 15,
      rejectScore: 30,
      greylisting: true,
      allowList: [`@${domainName}`],
    },
  },
  status: {
    phase: "ready",
    hostname,
    certificate: { trusted: true, notAfter: "2027-01-01T00:00:00Z" },
    services: [{ unit: "ταχυδρόμος", active: "ενεργή" }],
  },
};

const webmail = {
  id: "ιστ_01",
  kind: "mail.webmail",
  scope: { level: "server" },
  ...meta,
  spec: {},
  status: { phase: "ready", urls: [`ιστοταχυδρομείο.${domainName}`] },
};

const queued = [
  {
    id: "4613205978",
    queue: "deferred",
    sender: address,
    recipients: [{ address: "πέτρος@μακριά.ελ", reason: "Λήξη χρόνου" }],
    arrived: at,
    size: 2048,
  },
  {
    id: "7180293746",
    queue: "hold",
    sender: "",
    recipients: [{ address }],
    arrived: at,
    size: 4096,
  },
];

const message = {
  id: "7180293746",
  queue: "hold",
  sender: "ανεπιθύμητο@μακριά.ελ",
  from: "ανεπιθύμητο@μακριά.ελ",
  to: [address],
  subject: "Προσφορά",
  arrived: at,
  size: 4096,
  text: "Κείμενο",
  spam: { action: "κράτηση", score: "18", symbols: "ΣΥΜΒΟΛΟ" },
  parts: [{ name: "αρχείο.ζιπ", type: "εφαρμογή/ζιπ" }],
  headers: [{ name: "Θέμα", value: "Προσφορά" }],
};

const report = {
  domain: domainName,
  score: 58,
  address: "203.0.113.25",
  checkedAt: at,
  checks: [
    {
      id: "records",
      title: "Εγγραφές",
      state: "fail",
      detail: "Λεπτομέρεια",
      code: "records.conflicts",
      params: { count: "1" },
      fix: "publish_records",
      records: [
        { name: domainName, type: "MX", value: `10 ${hostname}`, purpose: "mx", found: true },
        {
          name: `_μτσ.${domainName}`,
          type: "TXT",
          value: "τιμή",
          purpose: "mta-sts",
          found: false,
          answers: ["άλλη"],
          conflict: "Σύγκρουση",
        },
        {
          name: `ρυθμίσεις.${domainName}`,
          type: "CNAME",
          value: hostname,
          purpose: "client-setup",
          found: false,
          error: "Αποτυχία",
        },
      ],
    },
    {
      id: "reverse_dns",
      title: "Αντίστροφο",
      state: "fail",
      detail: "Λεπτομέρεια",
      code: "reverse_dns.mismatch",
      params: { address: "203.0.113.25", answers: "άλλο.ελ", hostname },
    },
    {
      id: "dmarc",
      title: "Πολιτική",
      state: "warn",
      detail: "Λεπτομέρεια",
      code: "dmarc.none",
      fix: "dmarc_quarantine",
    },
    {
      id: "alignment",
      title: "Ευθυγράμμιση",
      state: "fail",
      detail: "Λεπτομέρεια",
      code: "alignment.failed_from",
      params: { failed: "20", total: "100", domain: domainName, sources: "198.51.100.7" },
    },
    {
      id: "port25",
      title: "Θύρα",
      state: "unknown",
      detail: "Λεπτομέρεια",
      code: "port25.unknown",
    },
  ],
};

const dmarc = [
  {
    id: "αναφ_01",
    domain: domainName,
    org: "παραλήπτης.ελ",
    email: "αναφορές@παραλήπτης.ελ",
    reportId: "αναφορά-1",
    begin: "2026-10-14T00:00:00Z",
    end: "2026-10-15T00:00:00Z",
    received: at,
    messages: 120,
    failed: 20,
    policy: "quarantine",
    rows: [
      {
        sourceIp: "198.51.100.7",
        count: 20,
        disposition: "quarantine",
        dkim: "fail",
        spf: "fail",
        headerFrom: domainName,
      },
      {
        sourceIp: "203.0.113.25",
        count: 100,
        disposition: "none",
        dkim: "pass",
        spf: "pass",
        headerFrom: domainName,
      },
    ],
  },
];

const tls = [
  {
    id: "αναφ_02",
    domain: domainName,
    org: "αποστολέας.ελ",
    reportId: "αναφορά-2",
    begin: "2026-10-14T00:00:00Z",
    end: "2026-10-15T00:00:00Z",
    received: at,
    successful: 300,
    failed: 2,
    policyType: "sts",
    failures: [{ resultType: "certificate-expired", count: 2, sendingIp: "192.0.2.4" }],
  },
];

const trace = {
  complete: true,
  messages: [
    {
      queueId: "4613205978",
      messageId: "μήνυμα-1@παράδειγμα.ελ",
      from: address,
      size: 2048,
      client: "πελάτης.ελ[192.0.2.4]",
      saslUser: address,
      received: at,
      status: "deferred",
      spam: { action: "αποδοχή", score: 1.5, required: 15, symbols: ["ΣΥΜΒΟΛΟ"] },
      recipients: [
        {
          address: "πέτρος@μακριά.ελ",
          status: "deferred",
          relay: "μακριά.ελ[198.51.100.9]:25",
          dsn: "4.4.1",
          detail: "Λήξη χρόνου",
          time: at,
        },
      ],
      events: [{ time: at, program: "ταχυδρόμος/σμτπ", text: "Γραμμή" }],
    },
  ],
};

const setup = {
  address,
  username: address,
  incoming: [{ protocol: "imap", host: hostname, port: 993, security: "tls" }],
  outgoing: [{ protocol: "smtp", host: hostname, port: 587, security: "starttls" }],
  sieve: { protocol: "sieve", host: hostname, port: 4190, security: "starttls" },
  autoconfig: `ρυθμίσεις.${domainName}/ταχυδρομείο`,
  webmail: `ιστοταχυδρομείο.${domainName}`,
};

const sieve = {
  active: "απαιτεί",
  scripts: [{ name: "ρακσέιλ", active: true }, { name: "ρουντκιούμπ" }],
};

const items = (list: unknown[]) => () => json({ items: list });

const api = fakeApi({
  "GET /api/v1/health": () => json({ status: "ok", checks: [] }),
  "GET /api/v1/kinds": () => json({ kinds: [...kinds, accountKind] }),
  "GET /api/v1/kinds/mail.server": () => json(serverKind),
  "GET /api/v1/kinds/mail.webmail": () => json(webmailKind),
  "GET /api/v1/kinds/core.account": () => json(accountKind),
  [`GET /api/v1/core/accounts/${encodeURIComponent(account.id)}`]: () =>
    json({
      id: account.id,
      kind: "core.account",
      scope: account,
      ...meta,
      spec: { name: "Άννα", slug: "άννα" },
      status: { phase: "ready" },
    }),
  "GET /api/v1/jobs": () => json({ jobs: [] }),
  "GET /api/v1/events": () => json({ events: [] }),
  "GET /api/v1/core/accounts": () =>
    json({ items: [{ id: account.id, spec: { slug: "άννα", name: "Άννα" } }] }),
  "GET /api/v1/mail/domains": items([domain]),
  [`GET /api/v1/mail/domains/${encodeURIComponent(domain.id)}`]: () => json(domain),
  "GET /api/v1/mail/mailboxes": items([mailbox, second]),
  [`GET /api/v1/mail/mailboxes/${encodeURIComponent(mailbox.id)}`]: () => json(mailbox),
  "GET /api/v1/mail/aliases": items([alias]),
  "GET /api/v1/mail/autoresponders": items([responder]),
  "GET /api/v1/mail/filters": items([filter]),
  "GET /api/v1/mail/app-passwords": items([appPassword]),
  "GET /api/v1/mail/imports": items([mailImport]),
  "GET /api/v1/mail/servers": items([server]),
  "GET /api/v1/mail/webmail": items([webmail]),
  "GET /api/v1/mail/queue": () => json({ messages: queued }),
  [`GET /api/v1/mail/queue/${message.id}`]: () => json(message),
  "GET /api/v1/mail/trace": () => json(trace),
  [`GET /api/v1/mail/domains/${encodeURIComponent(domain.id)}/trace`]: () => json(trace),
  [`GET /api/v1/mail/domains/${encodeURIComponent(domain.id)}/deliverability`]: () => json(report),
  [`GET /api/v1/mail/domains/${encodeURIComponent(domain.id)}/reports/dmarc`]: () =>
    json({ reports: dmarc }),
  [`GET /api/v1/mail/domains/${encodeURIComponent(domain.id)}/reports/tls`]: () =>
    json({ reports: tls }),
  [`GET /api/v1/mail/mailboxes/${encodeURIComponent(mailbox.id)}/quarantine`]: () =>
    json({ messages: [queued[1]] }),
  [`GET /api/v1/mail/mailboxes/${encodeURIComponent(mailbox.id)}/setup`]: () => json(setup),
  [`GET /api/v1/mail/mailboxes/${encodeURIComponent(mailbox.id)}/sieve`]: () => json(sieve),
});

// What the browser's Intl writes in the locale rather than the catalogs:
// sizes, and the record types DNS names in capitals.
const formatted = ["2 kB", "4.1 kB", "4 kB", "52 MB", "1 GiB", "2 GiB", "MX", "TXT", "CNAME"];

async function visit(path: string, ready: () => Promise<unknown>) {
  const result = renderApp(api, path, { locale: "en-XA" });
  // The first page loads the whole app in the pseudo-locale, its catalogs
  // made from the English ones, which can take seconds on a busy machine.
  await screen.findByRole("heading", { level: 1 }, { timeout: 15_000 });
  await ready();
  // Let the parts that load on their own, such as counts, settle.
  await new Promise((resolve) => setTimeout(resolve, 50));
  return result;
}

/** Opens a tab of the page, waits for its content and checks its words. */
async function openTab(
  user: ReturnType<typeof userEvent.setup>,
  tab: string,
  text: string | RegExp,
) {
  await user.click(screen.getByRole("tab", { name: x(tab) }));
  await waitFor(() =>
    expect(screen.getByRole("tab", { name: x(tab) })).toHaveAttribute("aria-selected", "true"),
  );
  await screen.findAllByText(text);
  await new Promise((resolve) => setTimeout(resolve, 50));
  expect(untranslatedText(document.body, formatted), tab).toEqual([]);
}

// Each page goes through every one of its tabs in a single test, which on
// a busy machine can take longer than the twenty seconds other tests have.
const throughTabs = { timeout: 60_000 };

describe("the mail screens in a pseudo-locale", () => {
  it.each<[string, string | RegExp]>([
    ["/mail", domainName],
    ["/mail/mailboxes", address],
    ["/mail/aliases", `πωλήσεις@${domainName}`],
    ["/mail/autoresponders", "Εκτός γραφείου"],
    [`/mail/filters?mailbox=${encodeURIComponent(mailbox.id)}`, "Ενημερωτικά"],
    [`/mail/spam?mailbox=${encodeURIComponent(mailbox.id)}`, address],
    ["/mail/deliverability", hostname],
    ["/mail/trace", "πέτρος@μακριά.ελ"],
    ["/mail/queue", "πέτρος@μακριά.ελ"],
    ["/mail/reports", "παραλήπτης.ελ"],
  ])("take every word of the list or tool at %s from the catalogs", async (path, text) => {
    const { unmount } = await visit(path, () => screen.findAllByText(text));
    expect(untranslatedText(document.body, formatted)).toEqual([]);
    unmount();
  });

  it("take every word of a domain's page from the catalogs", throughTabs, async () => {
    const user = userEvent.setup();
    const page = await visit(`/mail/domains/${domain.id}`, () => screen.findAllByText(address));
    expect(untranslatedText(document.body, formatted), "domain").toEqual([]);
    const domainTabs: [string, string][] = [
      ["DNS records", `_μτσ.${domainName}`],
      ["Deliverability", "Αποτυχία"],
      ["Reports", "παραλήπτης.ελ"],
      ["Message trace", "πέτρος@μακριά.ελ"],
    ];
    for (const [tab, text] of domainTabs) {
      await openTab(user, tab, text);
    }
    page.unmount();
  });

  it("take every word of a mailbox's page from the catalogs", throughTabs, async () => {
    const user = userEvent.setup();
    const page = await visit(`/mail/mailboxes/${mailbox.id}`, () => screen.findAllByText(address));
    expect(untranslatedText(document.body, formatted), "mailbox").toEqual([]);
    const mailboxTabs: [string, string | RegExp][] = [
      ["Quarantine", x("A bounce")],
      ["Filters", "Ενημερωτικά"],
      ["Automatic reply", "Επιστρέφω τη Δευτέρα."],
      ["App passwords", "Τηλέφωνο"],
      ["Mail apps", hostname],
      ["Imports", /παλιό\.ελ/],
      ["Sieve scripts", "ρουντκιούμπ"],
    ];
    for (const [tab, text] of mailboxTabs) {
      await openTab(user, tab, text);
    }
    page.unmount();
  });

  it.each([
    "/mail/domains/new",
    "/mail/mailboxes/new",
    "/mail/aliases/new",
    "/mail/autoresponders/new",
    "/mail/filters/new",
  ])("take every word of the form at %s from the catalogs", async (path) => {
    const { unmount } = await visit(path, () => screen.findByText(x("Preview the change")));
    expect(untranslatedText(document.body, formatted)).toEqual([]);
    unmount();
  });

  // The form's words: a group's and a field's names from the kinds' words.
  it.each([
    ["/settings/mail/server", "Outgoing relay"],
    ["/settings/mail/webmail", "Colors"],
    ["/settings/notifications", "Mail server settings"],
  ])("take every word of the mail settings at %s from the catalogs", async (path, text) => {
    const { unmount } = await visit(path, () => screen.findAllByText(x(text)));
    expect(untranslatedText(document.body, formatted)).toEqual([]);
    unmount();
  });

  it("take every word of the home screen's card from the catalogs", async () => {
    const { unmount } = await visit("/", () => screen.findByText(x("Open mail")));
    await screen.findByText(x("1 mail domain with 2 mailboxes"));
    expect(untranslatedText(document.body, formatted)).toEqual([]);
    unmount();
  });

  it("take every word of an account's mail tab from the catalogs", async () => {
    const user = userEvent.setup();
    const { unmount } = await visit(`/core/accounts/${account.id}`, () =>
      screen.findAllByText("Άννα"),
    );
    await openTab(user, "Mail", address);
    unmount();
  });

  it("take every word of a held message from the catalogs", async () => {
    const user = userEvent.setup();
    const { unmount } = await visit("/mail/queue", () => screen.findAllByText(address));
    await user.click(screen.getByRole("button", { name: x("Read 7180293746") }));
    await screen.findByText("Κείμενο");
    expect(untranslatedText(document.body, formatted)).toEqual([]);
    unmount();
  });
});
