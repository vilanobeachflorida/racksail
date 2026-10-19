import { Link } from "@tanstack/react-router";
import { Plus, Trash2 } from "lucide-react";
import { type FormEvent, type ReactNode, useId } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Checkbox } from "@/design/components/ui/choice";
import { Badge } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Input, Textarea } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import {
  type Algorithm,
  createSettings,
  type Nameservers,
  type NameserversSpec,
  type RecordType,
  type Settings,
  type SettingsSpec,
  saveNameservers,
  updateSettings,
  useNameserverSets,
  useSettings,
} from "../api";
import {
  invalidNumber,
  ListField,
  listOf,
  listText,
  NumberField,
  numberText,
  useFormState,
  useNumberError,
  wholeNumber,
} from "../forms";
import { DnsScreen, m } from "../i18n";
import { apex, defaultTemplate, splitList, templateRecords, templateRows } from "../model";
import { TypeSelect, useDnsChange } from "../parts";
import { algorithms } from "../screens/zone-settings";

/** A card of settings with its own Save, which previews the change first. */
function SettingsCard({
  title,
  description,
  children,
  onSubmit,
  dirty,
  invalid,
  may,
  onReset,
}: {
  title: string;
  description?: string;
  children: ReactNode;
  onSubmit: () => void;
  dirty: boolean;
  invalid?: boolean;
  may: boolean;
  onReset: () => void;
}) {
  const intl = useIntl();
  const id = useId();
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (!invalid) {
      onSubmit();
    }
  };
  return (
    <form onSubmit={submit} noValidate>
      <Card aria-labelledby={id}>
        <CardHeader>
          <CardTitle id={id}>{title}</CardTitle>
          {description ? <CardDescription>{description}</CardDescription> : null}
        </CardHeader>
        <CardContent>
          <fieldset disabled={!may} className="flex flex-col gap-4">
            {children}
          </fieldset>
        </CardContent>
        {may ? (
          <CardFooter className="justify-end gap-2">
            <Button variant="outline" onClick={onReset} disabled={!dirty}>
              {intl.formatMessage(m("dns.form.reset"))}
            </Button>
            <Button type="submit" disabled={!dirty || invalid}>
              {intl.formatMessage(m("dns.action.preview"))}
            </Button>
          </CardFooter>
        ) : null}
      </Card>
    </form>
  );
}

/** Saves the server's DNS settings with some of their fields changed. */
function useSaveSettings(settings: Settings | null) {
  const intl = useIntl();
  const api = useApi();
  const change = useDnsChange();
  const save = (
    changes: Partial<SettingsSpec>,
    drop: (keyof SettingsSpec)[],
    onApplied: () => void,
  ) => {
    const spec: Record<string, unknown> = { ...(settings?.spec ?? {}), ...changes };
    for (const key of drop) {
      delete spec[key];
    }
    for (const [key, value] of Object.entries(spec)) {
      if (value === undefined || value === "") {
        delete spec[key];
      }
    }
    const next = spec as SettingsSpec;
    change.start({
      title: intl.formatMessage(m("dns.server.saveTitle")),
      send: (options) =>
        settings
          ? updateSettings(api, settings, next, options)
          : createSettings(api, next, options),
      onApplied,
    });
  };
  return { save, dialog: change.dialog };
}

interface HostRow {
  key: string;
  name: string;
  addresses: string;
}

let nextHost = 0;
const hostKey = () => {
  nextHost++;
  return `host:${nextHost}`;
};

/** The server's own name servers, which zones name unless a reseller has vanity ones. */
function ServerNameservers({
  current,
  others,
}: {
  current: Nameservers | undefined;
  others: Nameservers[];
}) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const change = useDnsChange();
  const form = useFormState(
    () => ({
      hosts: (current?.spec.hosts ?? []).map(
        (h): HostRow => ({ key: hostKey(), name: h.name, addresses: listText(h.addresses) }),
      ),
      contact: current?.spec.contact ?? "",
    }),
    current?.spec,
  );
  const v = form.value;
  const may = allowed(current ? "dns.nameservers.update" : "dns.nameservers.create");
  const missing = v.hosts.some((h) => h.name.trim() === "");
  const glue = new Map((current?.status?.hosts ?? []).map((h) => [h.name, h.addresses ?? []]));
  const submit = () => {
    const spec: NameserversSpec = {
      hosts: v.hosts.map((h) => {
        const addresses = listOf(h.addresses);
        return {
          name: h.name.trim().toLowerCase().replace(/\.$/, ""),
          ...(addresses ? { addresses } : {}),
        };
      }),
      ...(v.contact.trim() ? { contact: v.contact.trim() } : {}),
    };
    change.start({
      title: intl.formatMessage(m("dns.server.nsSaveTitle")),
      send: (options) => saveNameservers(api, current, spec, options),
      onApplied: form.reset,
    });
  };
  const setHost = (key: string, next: Partial<HostRow>) =>
    form.set({ hosts: v.hosts.map((h) => (h.key === key ? { ...h, ...next } : h)) });
  return (
    <>
      <SettingsCard
        title={intl.formatMessage(m("dns.server.nsTitle"))}
        description={intl.formatMessage(m("dns.server.nsHelp"))}
        onSubmit={submit}
        dirty={form.dirty}
        invalid={missing || v.hosts.length === 0}
        may={may}
        onReset={form.reset}
      >
        <ul className="flex flex-col gap-3">
          {v.hosts.map((h, i) => (
            <li
              key={h.key}
              className="flex flex-wrap items-start gap-3 rounded-md border border-border p-3"
            >
              <Field
                label={intl.formatMessage(m("dns.server.nsName"), { n: i + 1 })}
                className="min-w-56 flex-1"
              >
                <Input
                  value={h.name}
                  onChange={(e) => setHost(h.key, { name: e.target.value })}
                  placeholder={`ns${i + 1}.example.net`}
                  spellCheck={false}
                  autoCapitalize="none"
                  translate="no"
                />
              </Field>
              <Field
                label={intl.formatMessage(m("dns.server.nsAddresses"))}
                description={intl.formatMessage(m("dns.server.nsAddressesHelp"))}
                className="min-w-56 flex-1"
              >
                <Textarea
                  value={h.addresses}
                  onChange={(e) => setHost(h.key, { addresses: e.target.value })}
                  rows={2}
                  className="font-mono"
                  spellCheck={false}
                  translate="no"
                />
              </Field>
              <Button
                variant="ghost"
                size="icon-sm"
                className="mt-6"
                aria-label={intl.formatMessage(m("dns.server.nsRemove"), {
                  name: h.name || String(i + 1),
                })}
                onClick={() => form.set({ hosts: v.hosts.filter((x) => x.key !== h.key) })}
              >
                <Trash2 aria-hidden="true" />
              </Button>
              {(glue.get(h.name) ?? []).length > 0 ? (
                <p className="basis-full text-muted-foreground text-xs">
                  {intl.formatMessage(m("dns.server.nsResolved"), {
                    name: h.name,
                    addresses: (glue.get(h.name) ?? []).join(", "),
                  })}
                </p>
              ) : null}
            </li>
          ))}
        </ul>
        <Button
          variant="outline"
          size="sm"
          className="self-start"
          onClick={() =>
            form.set({ hosts: [...v.hosts, { key: hostKey(), name: "", addresses: "" }] })
          }
        >
          <Plus aria-hidden="true" />
          {intl.formatMessage(m("dns.server.nsAdd"))}
        </Button>
        <Field
          label={intl.formatMessage(m("dns.settings.contact"))}
          description={intl.formatMessage(m("dns.server.nsContactHelp"))}
        >
          <Input
            type="email"
            value={v.contact}
            onChange={(e) => form.set({ contact: e.target.value })}
            className="max-w-md"
            placeholder="hostmaster@example.net"
            translate="no"
          />
        </Field>
        {others.length > 0 ? (
          <div className="flex flex-col gap-2">
            <p className="font-medium text-sm">{intl.formatMessage(m("dns.server.vanity"))}</p>
            <ul className="flex flex-col gap-1 text-sm">
              {others.map((set) => (
                <li key={set.id} className="flex flex-wrap items-center gap-2">
                  <Link
                    to={`/dns/nameservers/${set.id}`}
                    className="rounded-sm text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
                    translate="no"
                  >
                    {(set.spec.hosts ?? []).map((h) => h.name).join(", ")}
                  </Link>
                  <Badge variant="outline">
                    {intl.formatMessage(m("dns.server.vanityZones"), {
                      count: set.status?.zones ?? 0,
                    })}
                  </Badge>
                </li>
              ))}
            </ul>
          </div>
        ) : null}
      </SettingsCard>
      {change.dialog}
    </>
  );
}

/** The TTL, contact and signing algorithm zones have unless they choose their own. */
function ZoneDefaults({ settings }: { settings: Settings | null }) {
  const intl = useIntl();
  const allowed = usePermission();
  const numberError = useNumberError();
  const { save, dialog } = useSaveSettings(settings);
  const s = settings?.spec;
  const form = useFormState(
    () => ({
      ttl: numberText(s?.ttl),
      contact: s?.contact ?? "",
      algorithm: (s?.algorithm ?? "") as Algorithm | "",
    }),
    s,
  );
  const v = form.value;
  return (
    <>
      <SettingsCard
        title={intl.formatMessage(m("dns.server.defaults"))}
        description={intl.formatMessage(m("dns.server.defaultsHelp"))}
        onSubmit={() =>
          save(
            {
              ...(wholeNumber(v.ttl) ? { ttl: wholeNumber(v.ttl) } : {}),
              ...(v.contact.trim() ? { contact: v.contact.trim() } : {}),
              ...(v.algorithm ? { algorithm: v.algorithm } : {}),
            },
            [
              ...(wholeNumber(v.ttl) ? [] : ["ttl" as const]),
              ...(v.contact.trim() ? [] : ["contact" as const]),
              ...(v.algorithm ? [] : ["algorithm" as const]),
            ],
            form.reset,
          )
        }
        dirty={form.dirty}
        invalid={invalidNumber(v.ttl)}
        may={allowed("dns.settings.update")}
        onReset={form.reset}
      >
        <NumberField
          label={intl.formatMessage(m("dns.settings.ttl"))}
          description={intl.formatMessage(m("dns.server.ttlHelp"))}
          value={v.ttl}
          onChange={(ttl) => form.set({ ttl })}
          placeholder="3600"
          error={numberError(v.ttl)}
        />
        <Field
          label={intl.formatMessage(m("dns.settings.contact"))}
          description={intl.formatMessage(m("dns.server.contactHelp"))}
        >
          <Input
            type="email"
            value={v.contact}
            onChange={(e) => form.set({ contact: e.target.value })}
            className="max-w-md"
            placeholder="hostmaster@example.net"
            translate="no"
          />
        </Field>
        <Field label={intl.formatMessage(m("dns.settings.algorithm"))}>
          {(control) => (
            <Select
              value={v.algorithm || "default"}
              onValueChange={(a) =>
                form.set({ algorithm: a === "default" ? "" : (a as Algorithm) })
              }
            >
              <SelectTrigger {...control} className="max-w-md">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="default">
                  {intl.formatMessage(m("dns.server.algorithmDefault"))}
                </SelectItem>
                {algorithms.map((a) => (
                  <SelectItem key={a} value={a}>
                    <span translate="no">{a.toUpperCase()}</span>
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          )}
        </Field>
      </SettingsCard>
      {dialog}
    </>
  );
}

/** The records new zones start with, with placeholders for what each zone has. */
function DefaultRecords({ settings }: { settings: Settings | null }) {
  const intl = useIntl();
  const allowed = usePermission();
  const { save, dialog } = useSaveSettings(settings);
  const s = settings?.spec;
  const form = useFormState(
    () => ({
      rows: templateRows(
        (s?.defaultRecords ?? []).length > 0 ? s?.defaultRecords : defaultTemplate,
      ),
      empty: s?.noDefaultRecords === true,
      next: 0,
    }),
    s,
  );
  const v = form.value;
  const setRow = (key: string, next: { name?: string; type?: RecordType; value?: string }) =>
    form.set({ rows: v.rows.map((r) => (r.key === key ? { ...r, ...next } : r)) });
  const submit = () => {
    const records = templateRecords(v.rows);
    const same =
      JSON.stringify(records) === JSON.stringify(templateRecords(templateRows(defaultTemplate)));
    save(
      {
        ...(same ? {} : { defaultRecords: records }),
        ...(v.empty ? { noDefaultRecords: true } : {}),
      },
      [
        ...(same ? ["defaultRecords" as const] : []),
        ...(v.empty ? [] : ["noDefaultRecords" as const]),
      ],
      form.reset,
    );
  };
  return (
    <>
      <SettingsCard
        title={intl.formatMessage(m("dns.server.records"))}
        description={intl.formatMessage(m("dns.server.recordsHelp"))}
        onSubmit={submit}
        dirty={form.dirty}
        may={allowed("dns.settings.update")}
        onReset={form.reset}
      >
        <div className="flex items-start gap-2">
          <Checkbox
            id="dns-default-empty"
            checked={v.empty}
            onCheckedChange={(c) => form.set({ empty: c === true })}
          />
          <div className="flex flex-col gap-0.5">
            <Label htmlFor="dns-default-empty">
              {intl.formatMessage(m("dns.server.recordsEmpty"))}
            </Label>
            <p className="text-muted-foreground text-xs">
              {intl.formatMessage(m("dns.server.recordsEmptyHelp"))}
            </p>
          </div>
        </div>
        {v.empty ? null : (
          <>
            <ul className="flex flex-col gap-2">
              {v.rows.map((r) => (
                <li key={r.key} className="flex flex-wrap items-center gap-2">
                  <Input
                    value={r.name}
                    onChange={(e) => setRow(r.key, { name: e.target.value })}
                    aria-label={intl.formatMessage(m("dns.records.name"))}
                    placeholder={apex}
                    className="w-32"
                    spellCheck={false}
                    translate="no"
                  />
                  <TypeSelect
                    value={r.type}
                    onChange={(type) => setRow(r.key, { type })}
                    label={intl.formatMessage(m("dns.records.type"))}
                    className="w-28"
                  />
                  <Input
                    value={r.value}
                    onChange={(e) => setRow(r.key, { value: e.target.value })}
                    aria-label={intl.formatMessage(m("dns.records.value"))}
                    placeholder="{ipv4}"
                    className="min-w-48 flex-1 font-mono"
                    spellCheck={false}
                    translate="no"
                  />
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    aria-label={intl.formatMessage(m("dns.records.deleteOne"), {
                      name: r.name || apex,
                      type: r.type,
                    })}
                    onClick={() => form.set({ rows: v.rows.filter((x) => x.key !== r.key) })}
                  >
                    <Trash2 aria-hidden="true" />
                  </Button>
                </li>
              ))}
            </ul>
            <Button
              variant="outline"
              size="sm"
              className="self-start"
              onClick={() =>
                form.set({
                  rows: [
                    ...v.rows,
                    { key: `template:new:${v.next}`, name: apex, type: "TXT", value: "" },
                  ],
                  next: v.next + 1,
                })
              }
            >
              <Plus aria-hidden="true" />
              {intl.formatMessage(m("dns.records.add"))}
            </Button>
            <p className="text-muted-foreground text-xs">
              {intl.formatMessage(m("dns.server.placeholders"))}
            </p>
          </>
        )}
      </SettingsCard>
      {dialog}
    </>
  );
}

/** The local resolver, which the server and its services ask about the rest of the internet. */
function Resolver({ settings }: { settings: Settings | null }) {
  const intl = useIntl();
  const allowed = usePermission();
  const { save, dialog } = useSaveSettings(settings);
  const r = settings?.spec.resolver;
  const form = useFormState(
    () => ({
      on: !r?.disabled,
      forwarders: listText(r?.forwarders),
      keepSystem: r?.keepSystem === true,
    }),
    settings?.spec,
  );
  const v = form.value;
  const forwarders = splitList(v.forwarders);
  return (
    <>
      <SettingsCard
        title={intl.formatMessage(m("dns.server.resolver"))}
        description={intl.formatMessage(m("dns.server.resolverHelp"), {
          state: settings?.status?.resolver ?? "off",
        })}
        onSubmit={() =>
          save(
            {
              resolver: {
                ...(v.on ? {} : { disabled: true }),
                ...(forwarders.length > 0 ? { forwarders } : {}),
                ...(v.keepSystem ? { keepSystem: true } : {}),
              },
            },
            [],
            form.reset,
          )
        }
        dirty={form.dirty}
        may={allowed("dns.settings.update")}
        onReset={form.reset}
      >
        <div className="flex items-start gap-2">
          <Checkbox
            id="dns-resolver-on"
            checked={v.on}
            onCheckedChange={(c) => form.set({ on: c === true })}
          />
          <div className="flex flex-col gap-0.5">
            <Label htmlFor="dns-resolver-on">
              {intl.formatMessage(m("dns.server.resolverOn"))}
            </Label>
            <p className="text-muted-foreground text-xs">
              {intl.formatMessage(m("dns.server.resolverOnHelp"))}
            </p>
          </div>
        </div>
        {v.on ? (
          <>
            <ListField
              label={intl.formatMessage(m("dns.server.forwarders"))}
              description={intl.formatMessage(m("dns.server.forwardersHelp"))}
              value={v.forwarders}
              onChange={(text) => form.set({ forwarders: text })}
              placeholder={"9.9.9.9\n149.112.112.112"}
            />
            <div className="flex items-start gap-2">
              <Checkbox
                id="dns-resolver-keep"
                checked={v.keepSystem}
                onCheckedChange={(c) => form.set({ keepSystem: c === true })}
              />
              <div className="flex flex-col gap-0.5">
                <Label htmlFor="dns-resolver-keep">
                  {intl.formatMessage(m("dns.server.keepSystem"))}
                </Label>
                <p className="text-muted-foreground text-xs">
                  {intl.formatMessage(m("dns.server.keepSystemHelp"))}
                </p>
              </div>
            </div>
          </>
        ) : null}
      </SettingsCard>
      {dialog}
    </>
  );
}

/** The addresses Knot DNS answers on. */
function Listening({ settings }: { settings: Settings | null }) {
  const intl = useIntl();
  const allowed = usePermission();
  const { save, dialog } = useSaveSettings(settings);
  const form = useFormState(() => ({ listen: listText(settings?.spec.listen) }), settings?.spec);
  const listen = splitList(form.value.listen);
  return (
    <>
      <SettingsCard
        title={intl.formatMessage(m("dns.server.listen"))}
        description={intl.formatMessage(m("dns.server.listenHelp"))}
        onSubmit={() =>
          save(listen.length > 0 ? { listen } : {}, listen.length > 0 ? [] : ["listen"], form.reset)
        }
        dirty={form.dirty}
        may={allowed("dns.settings.update")}
        onReset={form.reset}
      >
        <ListField
          label={intl.formatMessage(m("dns.server.listenAddresses"))}
          value={form.value.listen}
          onChange={(text) => form.set({ listen: text })}
          placeholder={"203.0.113.10\n2001:db8::10"}
        />
      </SettingsCard>
      {dialog}
    </>
  );
}

/** Where the rest of the module's settings are kept. */
function More() {
  const intl = useIntl();
  const allowed = usePermission();
  const links = [
    {
      to: "/dns/secondaries",
      label: m("dns.server.secondaries"),
      help: m("dns.server.secondariesHelp"),
      permission: "dns.secondary.read",
    },
    {
      to: "/dns/connections",
      label: m("dns.server.connections"),
      help: m("dns.server.connectionsHelp"),
      permission: "dns.connection.read",
    },
    {
      to: "/dns/nameservers",
      label: m("dns.server.nameserverSets"),
      help: m("dns.server.nameserverSetsHelp"),
      permission: "dns.nameservers.read",
    },
  ].filter((l) => allowed(l.permission));
  if (links.length === 0) {
    return null;
  }
  return (
    <Card aria-labelledby="dns-more-title">
      <CardHeader>
        <CardTitle id="dns-more-title">{intl.formatMessage(m("dns.server.more"))}</CardTitle>
      </CardHeader>
      <CardContent>
        <ul className="flex flex-col gap-3">
          {links.map((l) => (
            <li key={l.to} className="flex flex-col">
              <Link
                to={l.to}
                className="self-start rounded-sm font-medium text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
              >
                {intl.formatMessage(l.label)}
              </Link>
              <span className="text-muted-foreground text-sm">{intl.formatMessage(l.help)}</span>
            </li>
          ))}
        </ul>
      </CardContent>
    </Card>
  );
}

function DnsSettings() {
  const intl = useIntl();
  const settings = useSettings();
  const sets = useNameserverSets();
  if (settings.isPending || sets.isPending) {
    return (
      <div className="mx-auto flex max-w-3xl flex-col gap-4" aria-busy="true">
        <Skeleton className="h-8 w-56" />
        <Skeleton className="h-48 w-full" />
        <Skeleton className="h-48 w-full" />
      </div>
    );
  }
  if (settings.isError || sets.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("dns.server.failed"))}
        error={settings.error ?? sets.error}
        onRetry={() => {
          void settings.refetch();
          void sets.refetch();
        }}
        headingLevel={1}
      />
    );
  }
  const list = sets.data.filter((s) => !s.deletedAt);
  const own = list.find((s) => s.scope.level === "server");
  const others = list.filter((s) => s !== own);
  return (
    <div className="mx-auto flex max-w-3xl flex-col gap-6">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(m("dns.server.title"))}</h1>
        <p className="text-muted-foreground">{intl.formatMessage(m("dns.server.description"))}</p>
      </header>
      <ServerNameservers current={own} others={others} />
      <ZoneDefaults settings={settings.data} />
      <DefaultRecords settings={settings.data} />
      <Resolver settings={settings.data} />
      <Listening settings={settings.data} />
      <More />
    </div>
  );
}

/** The server's DNS settings: name servers, what new zones get, the resolver and where Knot DNS answers. */
export default function DnsSettingsPage() {
  return (
    <DnsScreen>
      <DnsSettings />
    </DnsScreen>
  );
}
