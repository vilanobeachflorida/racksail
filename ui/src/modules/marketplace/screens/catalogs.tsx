import { useQuery } from "@tanstack/react-query";
import { Link, useSearch } from "@tanstack/react-router";
import { Library, Plus, RefreshCw, ShieldCheck, Store, Trash2 } from "lucide-react";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { useInSettingsFrame } from "@/app/settings/frame";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Badge } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input, Textarea } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, type Status, StatusDot } from "@/design/components/ui/states";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { useFormat } from "@/lib/format";
import { cn } from "@/lib/utils";
import { type Catalog, paths, useCatalogs } from "../api";
import { withMarketplaceMessages } from "../catalog";
import { m } from "../messages";
import { useChange } from "../parts";

/** The base64 key a catalog's .pub file holds: its first line that isn't a comment. */
export function keyOf(text: string): string {
  for (const line of text.split(/\r?\n/)) {
    const t = line.trim();
    if (t && !t.startsWith("#")) {
      return t;
    }
  }
  return "";
}

/** Decodes base64, or undefined when it isn't. */
function decode(b64: string): Uint8Array<ArrayBuffer> | undefined {
  try {
    const raw = atob(b64);
    const out = new Uint8Array(new ArrayBuffer(raw.length));
    for (let i = 0; i < raw.length; i++) {
      out[i] = raw.charCodeAt(i);
    }
    return out;
  } catch {
    return undefined;
  }
}

/**
 * A key's fingerprint, the SHA-256 of its 32 bytes in base64 as SSH writes
 * them, which a catalog's publisher can read out to compare; null for what
 * isn't an Ed25519 public key, which a query keeps as its answer, as it
 * keeps no undefined one.
 */
export async function fingerprint(key: string): Promise<string | null> {
  const bytes = decode(keyOf(key));
  if (bytes?.length !== 32) {
    return null;
  }
  const digest = new Uint8Array(await crypto.subtle.digest("SHA-256", bytes));
  return `SHA256:${btoa(String.fromCharCode(...digest)).replace(/=+$/, "")}`;
}

/** A key's fingerprint, worked out in the browser. */
function Fingerprint({ value }: { value: string }) {
  const intl = useIntl();
  const fp = useQuery({
    queryKey: ["marketplace", "fingerprint", value],
    queryFn: () => fingerprint(value),
  });
  if (fp.isPending) {
    return null;
  }
  return fp.data ? (
    <code className="break-all font-mono text-xs" translate="no">
      {fp.data}
    </code>
  ) : (
    <span className="text-danger text-xs">
      {intl.formatMessage(m("marketplace.catalogs.badKey"))}
    </span>
  );
}

/** How a catalog is: fetched, failing, off or not fetched yet. */
function catalogState(cat: Catalog): { status: Status; state: string } {
  if (cat.spec.disabled) {
    return { status: "off", state: "off" };
  }
  if (cat.status?.syncError) {
    return { status: "error", state: "failing" };
  }
  if (cat.status?.syncedAt) {
    return { status: "ok", state: "fetched" };
  }
  return { status: "pending", state: "waiting" };
}

/** One catalog with what was last fetched of it, and what can be done with it. */
function CatalogCard({
  cat,
  start,
}: {
  cat: Catalog;
  start: ReturnType<typeof useChange>["start"];
}) {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const allowed = usePermission();
  const { status, state } = catalogState(cat);
  const official = cat.status?.official ?? false;
  const toggle = () =>
    start(
      intl.formatMessage(
        m(
          cat.spec.disabled
            ? "marketplace.catalogs.turnOnTitle"
            : "marketplace.catalogs.turnOffTitle",
        ),
        {
          catalog: cat.spec.title,
        },
      ),
      undefined,
      {
        send: (options) =>
          unwrap(
            api.PUT("/api/v1/core/catalogs/{id}", {
              params: { path: { id: cat.id }, query: { dryRun: options.dryRun ?? false } },
              body: { spec: { ...cat.spec, disabled: !cat.spec.disabled }, revision: cat.revision },
            }),
          ) as Promise<ChangeSet>,
      },
    );
  return (
    <li>
      <Card>
        <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-3">
          <div className="flex min-w-0 flex-col gap-1">
            <CardTitle className="flex flex-wrap items-center gap-2">
              {cat.spec.title}
              {official ? (
                <Badge variant="outline">
                  <ShieldCheck aria-hidden="true" />
                  {intl.formatMessage(m("marketplace.trust.official"))}
                </Badge>
              ) : (
                <Badge variant="outline">
                  {intl.formatMessage(m("marketplace.catalogs.thirdParty"))}
                </Badge>
              )}
            </CardTitle>
            <CardDescription className="break-all">{cat.spec.url}</CardDescription>
          </div>
          <StatusDot
            status={status}
            label={intl.formatMessage(m("marketplace.catalogs.state"), { state })}
          />
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <dl className="grid gap-x-6 gap-y-2 text-sm sm:grid-cols-[max-content_1fr]">
            <dt className="text-muted-foreground">
              {intl.formatMessage(m("marketplace.catalogs.name"))}
            </dt>
            <dd className="font-mono text-xs" translate="no">
              {cat.spec.name}
            </dd>
            <dt className="text-muted-foreground">
              {intl.formatMessage(m("marketplace.catalogs.items"))}
            </dt>
            <dd>{intl.formatNumber(cat.status?.items ?? 0)}</dd>
            <dt className="text-muted-foreground">
              {intl.formatMessage(m("marketplace.catalogs.fetched"))}
            </dt>
            <dd>
              {cat.status?.syncedAt
                ? intl.formatMessage(m("marketplace.catalogs.fetchedAt"), {
                    when: f.relative(new Date(cat.status.syncedAt)),
                    built: cat.status.built ? f.dateTime(new Date(cat.status.built)) : "",
                  })
                : intl.formatMessage(m("marketplace.catalogs.never"))}
            </dd>
            <dt className="text-muted-foreground">
              {intl.formatMessage(m("marketplace.catalogs.keys"), {
                count: (cat.spec.keys ?? []).length,
              })}
            </dt>
            <dd className="flex flex-col gap-1">
              {(cat.spec.keys ?? []).map((k) => (
                <Fingerprint key={k} value={k} />
              ))}
            </dd>
            {(cat.spec.mirrors ?? []).length > 0 ? (
              <>
                <dt className="text-muted-foreground">
                  {intl.formatMessage(m("marketplace.catalogs.mirrors"))}
                </dt>
                <dd className="flex flex-col gap-1 break-all">
                  {(cat.spec.mirrors ?? []).map((u) => (
                    <span key={u}>{u}</span>
                  ))}
                </dd>
              </>
            ) : null}
          </dl>
          {cat.status?.syncError && !cat.spec.disabled ? (
            <p className="text-danger text-sm" role="status">
              {intl.formatMessage(m("marketplace.catalogs.error"), {
                reason: cat.status.syncError,
              })}
            </p>
          ) : null}
          <div className="flex flex-wrap gap-2">
            <Button asChild variant="outline" size="sm">
              <Link to={paths.browse} search={{ catalog: cat.spec.name }}>
                <Store aria-hidden="true" />
                {intl.formatMessage(m("marketplace.catalogs.browse"))}
              </Link>
            </Button>
            {allowed("core.catalog.sync") && !cat.spec.disabled ? (
              <Button
                variant="outline"
                size="sm"
                onClick={() =>
                  start(
                    intl.formatMessage(m("marketplace.catalogs.fetchTitle"), {
                      catalog: cat.spec.title,
                    }),
                    undefined,
                    {
                      send: (options) =>
                        unwrap(
                          api.POST("/api/v1/core/catalogs/{id}/actions/sync", {
                            params: {
                              path: { id: cat.id },
                              query: { dryRun: options.dryRun ?? false },
                            },
                          }),
                        ) as Promise<ChangeSet>,
                    },
                  )
                }
              >
                <RefreshCw aria-hidden="true" />
                {intl.formatMessage(m("marketplace.catalogs.fetch"))}
              </Button>
            ) : null}
            {allowed("core.catalog.update") ? (
              <Button variant="ghost" size="sm" onClick={toggle}>
                {intl.formatMessage(
                  m(
                    cat.spec.disabled
                      ? "marketplace.catalogs.turnOn"
                      : "marketplace.catalogs.turnOff",
                  ),
                )}
              </Button>
            ) : null}
            {allowed("core.catalog.delete") && !official ? (
              <Button
                variant="ghost"
                size="sm"
                onClick={() =>
                  start(
                    intl.formatMessage(m("marketplace.catalogs.removeTitle"), {
                      catalog: cat.spec.title,
                    }),
                    undefined,
                    {
                      send: (options) =>
                        unwrap(
                          api.DELETE("/api/v1/core/catalogs/{id}", {
                            params: {
                              path: { id: cat.id },
                              query: { dryRun: options.dryRun ?? false, revision: cat.revision },
                            },
                          }),
                        ) as Promise<ChangeSet>,
                    },
                  )
                }
              >
                <Trash2 aria-hidden="true" />
                {intl.formatMessage(m("marketplace.catalogs.remove"))}
              </Button>
            ) : null}
          </div>
        </CardContent>
      </Card>
    </li>
  );
}

/** The names catalogs take, as the panel checks them. */
const namePattern = /^[a-z0-9][a-z0-9-]{1,62}$/;

/**
 * Adding a catalog from its URL and the public key that signs its index:
 * whoever holds that key can offer software to install here, so the form
 * says so and shows the key's fingerprint to compare with its publisher's.
 */
function AddCatalog({
  onDone,
  start,
}: {
  onDone: () => void;
  start: ReturnType<typeof useChange>["start"];
}) {
  const intl = useIntl();
  const api = useApi();
  const [name, setName] = useState("");
  const [title, setTitle] = useState("");
  const [url, setURL] = useState("");
  const [key, setKey] = useState("");
  const [mirrors, setMirrors] = useState("");
  const [tried, setTried] = useState(false);
  const problems: Record<string, string> = {};
  if (!namePattern.test(name)) {
    problems.name = intl.formatMessage(m("marketplace.catalogs.nameInvalid"));
  }
  if (!title.trim()) {
    problems.title = intl.formatMessage(m("marketplace.catalogs.titleMissing"));
  }
  if (!/^https?:\/\/[^\s/?#]+[^\s?#]*$/.test(url.trim())) {
    problems.url = intl.formatMessage(m("marketplace.catalogs.urlInvalid"));
  }
  if (!keyOf(key)) {
    problems.key = intl.formatMessage(m("marketplace.catalogs.keyMissing"));
  }
  const show = (field: string) => (tried ? problems[field] : undefined);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    setTried(true);
    if (Object.keys(problems).length > 0) {
      return;
    }
    const spec = {
      name,
      title: title.trim(),
      url: url.trim(),
      keys: [keyOf(key)],
      ...(mirrors.trim()
        ? {
            mirrors: mirrors
              .split(/\r?\n/)
              .map((s) => s.trim())
              .filter(Boolean),
          }
        : {}),
    };
    start(
      intl.formatMessage(m("marketplace.catalogs.addTitle"), { catalog: spec.title }),
      undefined,
      {
        send: (options) =>
          unwrap(
            api.POST("/api/v1/core/catalogs", {
              params: { query: { dryRun: options.dryRun ?? false } },
              body: { spec },
            }),
          ) as Promise<ChangeSet>,
      },
    );
  };
  return (
    <Card>
      <CardHeader>
        <CardTitle>{intl.formatMessage(m("marketplace.catalogs.add"))}</CardTitle>
        <CardDescription>{intl.formatMessage(m("marketplace.catalogs.addHelp"))}</CardDescription>
      </CardHeader>
      <CardContent>
        <Form className="flex flex-col gap-4" onSubmit={submit}>
          <section
            data-critical=""
            className="critical-area rounded-lg border-2 border-critical-warning p-3 text-sm"
          >
            {intl.formatMessage(m("marketplace.catalogs.trustWarning"))}
          </section>
          <div className="grid gap-4 sm:grid-cols-2">
            <Field
              label={intl.formatMessage(m("marketplace.catalogs.title.field"))}
              description={intl.formatMessage(m("marketplace.catalogs.title.help"))}
              {...(show("title") ? { error: show("title") } : {})}
            >
              <Input value={title} onChange={(e) => setTitle(e.target.value)} />
            </Field>
            <Field
              label={intl.formatMessage(m("marketplace.catalogs.name"))}
              description={intl.formatMessage(m("marketplace.catalogs.name.help"))}
              {...(show("name") ? { error: show("name") } : {})}
            >
              <Input
                value={name}
                className="font-mono"
                spellCheck={false}
                autoComplete="off"
                onChange={(e) => setName(e.target.value.trim().toLowerCase())}
              />
            </Field>
          </div>
          <Field
            label={intl.formatMessage(m("marketplace.catalogs.url"))}
            description={intl.formatMessage(m("marketplace.catalogs.url.help"))}
            {...(show("url") ? { error: show("url") } : {})}
          >
            <Input
              type="url"
              value={url}
              spellCheck={false}
              onChange={(e) => setURL(e.target.value)}
            />
          </Field>
          <Field
            label={intl.formatMessage(m("marketplace.catalogs.key"))}
            description={intl.formatMessage(m("marketplace.catalogs.key.help"))}
            {...(show("key") ? { error: show("key") } : {})}
          >
            <Textarea
              value={key}
              className="font-mono"
              spellCheck={false}
              rows={3}
              onChange={(e) => setKey(e.target.value)}
            />
          </Field>
          {keyOf(key) ? (
            <p className="flex flex-wrap items-center gap-2 text-sm">
              <span className="text-muted-foreground">
                {intl.formatMessage(m("marketplace.catalogs.fingerprint"))}
              </span>
              <Fingerprint value={key} />
            </p>
          ) : null}
          <Field
            label={intl.formatMessage(m("marketplace.catalogs.mirrors"))}
            description={intl.formatMessage(m("marketplace.catalogs.mirrors.help"))}
          >
            <Textarea
              value={mirrors}
              spellCheck={false}
              rows={2}
              onChange={(e) => setMirrors(e.target.value)}
            />
          </Field>
          <div className="flex flex-wrap justify-end gap-2">
            <Button type="button" variant="ghost" onClick={onDone}>
              {intl.formatMessage(m("marketplace.catalogs.cancel"))}
            </Button>
            <Button type="submit">{intl.formatMessage(m("marketplace.catalogs.review"))}</Button>
          </div>
        </Form>
      </CardContent>
    </Card>
  );
}

/**
 * The catalogs the panel offers items from: the official one and those an
 * admin added, with the keys their indexes must be signed by, what was
 * last fetched and why a fetch failed; fetching one now, turning it off and
 * on, removing it, and adding another.
 */
function Catalogs() {
  const intl = useIntl();
  const allowed = usePermission();
  const search = useSearch({ strict: false }) as { new?: unknown };
  const [adding, setAdding] = useState(Boolean(search.new));
  const catalogs = useCatalogs();
  const change = useChange({ onApplied: () => setAdding(false) });
  const list = catalogs.data ?? [];
  const inSettings = useInSettingsFrame();
  return (
    <div className="mx-auto flex max-w-4xl flex-col gap-6">
      <header
        className={cn(
          "flex flex-wrap items-start justify-between gap-4",
          inSettings && "justify-end empty:hidden",
        )}
      >
        {inSettings ? null : (
          <div className="flex min-w-0 flex-col gap-1">
            <h1 className="font-semibold text-2xl">
              {intl.formatMessage(m("marketplace.catalogs.title"))}
            </h1>
            <p className="text-muted-foreground">
              {intl.formatMessage(m("marketplace.catalogs.description"))}
            </p>
          </div>
        )}
        {allowed("core.catalog.create") && !adding ? (
          <Button aria-expanded={false} onClick={() => setAdding(true)}>
            <Plus aria-hidden="true" />
            {intl.formatMessage(m("marketplace.catalogs.add"))}
          </Button>
        ) : null}
      </header>
      {adding ? <AddCatalog onDone={() => setAdding(false)} start={change.start} /> : null}
      {catalogs.isPending ? (
        <Skeleton className="h-48 w-full" />
      ) : catalogs.isError ? (
        <ErrorState
          title={intl.formatMessage(m("marketplace.catalogs.failed"))}
          error={catalogs.error}
          onRetry={() => void catalogs.refetch()}
        />
      ) : list.length === 0 ? (
        <EmptyState
          icon={Library}
          title={intl.formatMessage(m("marketplace.catalogs.empty"))}
          description={intl.formatMessage(m("marketplace.catalogs.emptyHelp"))}
        />
      ) : (
        <ul className="flex flex-col gap-4">
          {list.map((cat) => (
            <CatalogCard key={cat.id} cat={cat} start={change.start} />
          ))}
        </ul>
      )}
      {change.dialog}
    </div>
  );
}

export default withMarketplaceMessages(Catalogs);
