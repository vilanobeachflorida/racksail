import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import type { ChangeSet } from "@/lib/changes";

export type MailDomain = Schemas["MailDomain"];
export type DomainSpec = Schemas["MailDomainSpec"];
export type MailMailbox = Schemas["MailMailbox"];
export type MailboxSpec = Schemas["MailboxSpec"];
export type MailAlias = Schemas["MailAlias"];
export type AliasSpec = Schemas["MailAliasSpec"];
export type MailAutoresponder = Schemas["MailAutoresponder"];
export type AutoresponderSpec = Schemas["MailAutoresponderSpec"];
export type MailFilter = Schemas["MailFilter"];
export type FilterSpec = Schemas["MailFilterSpec"];
export type FilterRule = Schemas["MailFilterRule"];
export type MailAppPassword = Schemas["MailAppPassword"];
export type MailImport = Schemas["MailImport"];
export type ImportSpec = Schemas["MailImportSpec"];
export type MailServer = Schemas["MailServer"];
export type MailWebmail = Schemas["MailWebmail"];
export type QueuedMessage = Schemas["MailQueuedMessage"];
export type MessageView = Schemas["MailMessageView"];
export type Trace = Schemas["MailTrace"];
export type TraceMessage = Schemas["MailTraceMessage"];
export type DMARCReport = Schemas["MailDMARCReport"];
export type TLSReport = Schemas["MailTLSReport"];
export type Deliverability = Schemas["MailDeliverability"];
export type DeliverabilityCheck = Schemas["MailDeliverabilityCheck"];
export type Fix = NonNullable<DeliverabilityCheck["fix"]>;
export type ExpectedRecord = Schemas["MailExpectedRecord"];
export type RecordCheck = Schemas["MailRecordCheck"];
export type SieveView = Schemas["MailSieveView"];
export type WebmailSession = Schemas["MailWebmailSession"];
export type ClientSetup = Schemas["MailClientSetup"];

/** The kinds of the module, by what the screens call them. */
export const kinds = {
  server: "mail.server",
  domain: "mail.domain",
  mailbox: "mail.mailbox",
  alias: "mail.alias",
  autoresponder: "mail.autoresponder",
  filter: "mail.filter",
  appPassword: "mail.app_password",
  import: "mail.import",
  webmail: "mail.webmail",
} as const;

/** The queries of what isn't a resource start with this. */
export const mailKey = ["mail"] as const;

/** The most of a kind's resources one request lists; lists follow pages up to listCap. */
const pageSize = 1000;
const listCap = 5000;

interface Page<T> {
  items?: T[] | null;
  next?: string;
}

/** Every resource a list operation answers, page after page, up to listCap. */
async function all<T>(page: (cursor?: string) => Promise<Page<T>>): Promise<T[]> {
  const out: T[] = [];
  let cursor: string | undefined;
  do {
    const p = await page(cursor);
    out.push(...(p.items ?? []));
    cursor = p.next;
  } while (cursor && out.length < listCap);
  return out;
}

/** What a list asks: an owner, as scope=account:<id>, and the index a kind has. */
export interface ListQuery {
  scope?: string;
  mailbox?: string;
}

const query = (q: ListQuery, cursor?: string) => ({
  limit: pageSize,
  ...(q.scope ? { scope: q.scope } : {}),
  ...(cursor ? { cursor } : {}),
});

export function listDomains(api: ApiClient, q: ListQuery = {}): Promise<MailDomain[]> {
  return all((cursor) =>
    unwrap(
      api.GET("/api/v1/mail/domains", { params: { query: { ...query(q, cursor), sort: "name" } } }),
    ),
  );
}

export function listMailboxes(api: ApiClient, q: ListQuery = {}): Promise<MailMailbox[]> {
  return all((cursor) =>
    unwrap(
      api.GET("/api/v1/mail/mailboxes", {
        params: { query: { ...query(q, cursor), sort: "address" } },
      }),
    ),
  );
}

export function listAliases(api: ApiClient, q: ListQuery = {}): Promise<MailAlias[]> {
  return all((cursor) =>
    unwrap(
      api.GET("/api/v1/mail/aliases", {
        params: { query: { ...query(q, cursor), sort: "address" } },
      }),
    ),
  );
}

export function listAutoresponders(
  api: ApiClient,
  q: ListQuery = {},
): Promise<MailAutoresponder[]> {
  return all((cursor) =>
    unwrap(
      api.GET("/api/v1/mail/autoresponders", {
        params: { query: { ...query(q, cursor), ...(q.mailbox ? { mailbox: q.mailbox } : {}) } },
      }),
    ),
  );
}

export function listFilters(api: ApiClient, q: ListQuery = {}): Promise<MailFilter[]> {
  return all((cursor) =>
    unwrap(
      api.GET("/api/v1/mail/filters", {
        params: { query: { ...query(q, cursor), ...(q.mailbox ? { mailbox: q.mailbox } : {}) } },
      }),
    ),
  );
}

export function listAppPasswords(api: ApiClient, q: ListQuery = {}): Promise<MailAppPassword[]> {
  return all((cursor) =>
    unwrap(
      api.GET("/api/v1/mail/app-passwords", {
        params: { query: { ...query(q, cursor), ...(q.mailbox ? { mailbox: q.mailbox } : {}) } },
      }),
    ),
  );
}

export function listImports(api: ApiClient, q: ListQuery = {}): Promise<MailImport[]> {
  return all((cursor) =>
    unwrap(
      api.GET("/api/v1/mail/imports", {
        params: { query: { ...query(q, cursor), ...(q.mailbox ? { mailbox: q.mailbox } : {}) } },
      }),
    ),
  );
}

export function getDomain(api: ApiClient, id: string): Promise<MailDomain> {
  return unwrap(api.GET("/api/v1/mail/domains/{id}", { params: { path: { id } } }));
}

export function getMailbox(api: ApiClient, id: string): Promise<MailMailbox> {
  return unwrap(api.GET("/api/v1/mail/mailboxes/{id}", { params: { path: { id } } }));
}

/** The mail server's settings, or null before the first domain sets it up. */
export async function getServer(api: ApiClient): Promise<MailServer | null> {
  const page = await unwrap(api.GET("/api/v1/mail/servers", { params: { query: { limit: 1 } } }));
  return page.items?.[0] ?? null;
}

/** Webmail's settings, or null while it isn't set up. */
export async function getWebmail(api: ApiClient): Promise<MailWebmail | null> {
  const page = await unwrap(api.GET("/api/v1/mail/webmail", { params: { query: { limit: 1 } } }));
  return page.items?.[0] ?? null;
}

export async function getQueue(api: ApiClient): Promise<QueuedMessage[]> {
  const q = await unwrap(api.GET("/api/v1/mail/queue"));
  return q.messages ?? [];
}

export function getQueueMessage(api: ApiClient, queueId: string): Promise<MessageView> {
  return unwrap(api.GET("/api/v1/mail/queue/{queueId}", { params: { path: { queueId } } }));
}

/** What a trace looks for: some text, since a time. */
export interface TraceQuery {
  q?: string;
  since?: string;
}

/** Traces the server's messages, or a domain's when one is given. */
export function traceMail(api: ApiClient, q: TraceQuery, domain?: string): Promise<Trace> {
  const params = {
    query: { ...(q.q ? { q: q.q } : {}), ...(q.since ? { since: q.since } : {}), limit: 200 },
  };
  return domain
    ? unwrap(
        api.GET("/api/v1/mail/domains/{id}/trace", { params: { ...params, path: { id: domain } } }),
      )
    : unwrap(api.GET("/api/v1/mail/trace", { params }));
}

export async function dmarcReports(
  api: ApiClient,
  domain: string,
  since?: string,
): Promise<DMARCReport[]> {
  const out = await unwrap(
    api.GET("/api/v1/mail/domains/{id}/reports/dmarc", {
      params: { path: { id: domain }, query: { limit: 500, ...(since ? { since } : {}) } },
    }),
  );
  return out.reports ?? [];
}

export async function tlsReports(
  api: ApiClient,
  domain: string,
  since?: string,
): Promise<TLSReport[]> {
  const out = await unwrap(
    api.GET("/api/v1/mail/domains/{id}/reports/tls", {
      params: { path: { id: domain }, query: { limit: 500, ...(since ? { since } : {}) } },
    }),
  );
  return out.reports ?? [];
}

export function checkDeliverability(api: ApiClient, domain: string): Promise<Deliverability> {
  return unwrap(
    api.GET("/api/v1/mail/domains/{id}/deliverability", { params: { path: { id: domain } } }),
  );
}

/** Previews, or makes, the change a deliverability check offers. */
export async function fixDeliverability(
  api: ApiClient,
  domain: string,
  fix: Fix,
  options: { dryRun?: boolean; idempotencyKey?: string },
): Promise<ChangeSet> {
  return (await unwrap(
    api.POST("/api/v1/mail/domains/{id}/deliverability/fix", {
      params: {
        path: { id: domain },
        query: options.dryRun ? { dryRun: true } : {},
        header: options.idempotencyKey ? { "Idempotency-Key": options.idempotencyKey } : {},
      },
      body: { fix },
    }),
  )) as unknown as ChangeSet;
}

export async function getQuarantine(api: ApiClient, mailbox: string): Promise<QueuedMessage[]> {
  const out = await unwrap(
    api.GET("/api/v1/mail/mailboxes/{id}/quarantine", { params: { path: { id: mailbox } } }),
  );
  return out.messages ?? [];
}

export function getQuarantined(
  api: ApiClient,
  mailbox: string,
  queueId: string,
): Promise<MessageView> {
  return unwrap(
    api.GET("/api/v1/mail/mailboxes/{id}/quarantine/{queueId}", {
      params: { path: { id: mailbox, queueId } },
    }),
  );
}

export function openWebmail(api: ApiClient, mailbox: string): Promise<WebmailSession> {
  return unwrap(
    api.POST("/api/v1/mail/mailboxes/{id}/webmail", { params: { path: { id: mailbox } } }),
  );
}

export async function appleProfile(api: ApiClient, mailbox: string): Promise<Blob> {
  return (await unwrap(
    api.GET("/api/v1/mail/mailboxes/{id}/profile", {
      params: { path: { id: mailbox } },
      parseAs: "blob",
    }),
  )) as unknown as Blob;
}

export function getSieve(api: ApiClient, mailbox: string): Promise<SieveView> {
  return unwrap(
    api.GET("/api/v1/mail/mailboxes/{id}/sieve", { params: { path: { id: mailbox } } }),
  );
}

export function getClientSetup(api: ApiClient, mailbox: string): Promise<ClientSetup> {
  return unwrap(
    api.GET("/api/v1/mail/mailboxes/{id}/setup", { params: { path: { id: mailbox } } }),
  );
}

/**
 * Opens webmail signed in as a mailbox: the token goes to webmail's
 * sign-in in a form posted to a new tab, never in an address, which
 * browsers keep in their history.
 */
export function postToWebmail(session: WebmailSession, doc: Document = document) {
  const form = doc.createElement("form");
  form.method = "POST";
  form.action = session.url;
  form.target = "_blank";
  form.rel = "noopener";
  const field = doc.createElement("input");
  field.type = "hidden";
  field.name = session.field;
  field.value = session.token;
  form.append(field);
  doc.body.append(form);
  form.submit();
  form.remove();
}

/** Saves a file the panel answered with, under a name. */
export function saveBlob(blob: Blob, name: string, doc: Document = document) {
  const url = URL.createObjectURL(blob);
  const a = doc.createElement("a");
  a.href = url;
  a.download = name;
  doc.body.append(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

/** The domain of an address. */
export function domainOf(address: string): string {
  const at = address.lastIndexOf("@");
  return at < 0 ? "" : address.slice(at + 1);
}

/** What a mailbox keeps of a kind that belongs to mailboxes, such as its filters. */
export function mailboxQuery(mailbox: {
  id: string;
  scope: { level: string; id?: string };
}): ListQuery {
  const scope = scopeParam(mailbox.scope);
  return { ...(scope ? { scope } : {}), mailbox: mailbox.id };
}

/** The owner of a resource as a list's scope parameter. */
export function scopeParam(scope: { level: string; id?: string } | undefined): string | undefined {
  if (!scope || scope.level === "server" || !scope.id) {
    return undefined;
  }
  return `${scope.level}:${scope.id}`;
}
