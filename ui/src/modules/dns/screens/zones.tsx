import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { FileInput, Globe, Plus, Settings } from "lucide-react";
import { type FormEvent, useId, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { useShowOnScreen } from "@/app/contributions";
import { useSession } from "@/app/identity/session";
import { usePermission } from "@/app/modules";
import { newResourceID } from "@/app/screens/resources/ids";
import { phaseOf } from "@/app/screens/resources/kinds";
import { DataTable } from "@/design/components/data-table/data-table";
import type { Column } from "@/design/components/data-table/model";
import { Button } from "@/design/components/ui/button";
import { Checkbox } from "@/design/components/ui/choice";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { Alert, Badge } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { designMessages } from "@/design/messages";
import { useApi } from "@/lib/api/context";
import { createReverseZone, createZone, useConnections, useZones, type Zone } from "../api";
import { DnsScreen, m } from "../i18n";
import {
  classlessBlock,
  classlessZone,
  cleanZoneName,
  isReverseZone,
  validBlock,
  validZoneName,
} from "../model";
import {
  OwnerField,
  SigningBadge,
  useDnsChange,
  useOwnerChoice,
  useOwnerName,
  ZoneState,
} from "../parts";

const phases = ["pending", "applying", "ready", "degraded", "failed", "deleting"] as const;

/** Asks for a new zone's name and owner, and whether this server or an outside service serves it. */
function NewZoneDialog({ onClose }: { onClose: () => void }) {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  // ?owner= comes from a screen of whoever the zone is for, such as an account's.
  const search = useSearch({ strict: false }) as { owner?: unknown };
  const owner = useOwnerChoice(true, typeof search.owner === "string" ? search.owner : undefined);
  const connections = useConnections();
  const change = useDnsChange();
  const [name, setName] = useState("");
  const [mode, setMode] = useState<"primary" | "external">("primary");
  const [connection, setConnection] = useState("");
  const [empty, setEmpty] = useState(false);
  const [tried, setTried] = useState(false);
  const formId = useId();
  const nameError =
    tried && !validZoneName(name) ? intl.formatMessage(m("dns.newZone.nameInvalid")) : undefined;
  const connectionError =
    tried && mode === "external" && connection === ""
      ? intl.formatMessage(m("dns.newZone.connectionMissing"))
      : undefined;
  const usable = (connections.data ?? []).filter((c) => !c.deletedAt);

  const submit = (event: FormEvent) => {
    event.preventDefault();
    setTried(true);
    if (!validZoneName(name) || !owner.scope || (mode === "external" && connection === "")) {
      return;
    }
    const zone = cleanZoneName(name);
    const id = newResourceID("zone");
    const scope = owner.scope;
    change.start({
      title: intl.formatMessage(m("dns.newZone.preview"), { zone }),
      send: (options) =>
        createZone(
          api,
          {
            id,
            scope,
            spec: {
              name: zone,
              ...(mode === "external" ? { mode, connection } : {}),
              ...(empty ? { empty: true } : {}),
            },
          },
          options,
        ),
      onApplied: () => {
        onClose();
        void navigate({ to: `/dns/zones/${id}` });
      },
    });
  };

  return (
    <>
      <Dialog open onOpenChange={(open) => !open && onClose()}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>{intl.formatMessage(m("dns.newZone.title"))}</DialogTitle>
            <DialogDescription>
              {intl.formatMessage(m("dns.newZone.description"))}
            </DialogDescription>
          </DialogHeader>
          <Form id={formId} className="flex flex-col gap-4" onSubmit={submit}>
            <Field
              label={intl.formatMessage(m("dns.newZone.name"))}
              description={intl.formatMessage(m("dns.newZone.nameHelp"))}
              error={nameError}
            >
              <Input
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="example.com"
                spellCheck={false}
                autoCapitalize="none"
                translate="no"
                autoFocus
              />
            </Field>
            <OwnerField owner={owner} label={intl.formatMessage(m("dns.owner.label"))} />
            <Field label={intl.formatMessage(m("dns.newZone.mode"))}>
              {(control) => (
                <Select value={mode} onValueChange={(v) => setMode(v as "primary" | "external")}>
                  <SelectTrigger {...control} className="max-w-md">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="primary">
                      {intl.formatMessage(m("dns.mode.primary"))}
                    </SelectItem>
                    <SelectItem value="external" disabled={usable.length === 0}>
                      {intl.formatMessage(m("dns.mode.external"))}
                    </SelectItem>
                  </SelectContent>
                </Select>
              )}
            </Field>
            {mode === "external" ? (
              <Field
                label={intl.formatMessage(m("dns.newZone.connection"))}
                description={intl.formatMessage(m("dns.newZone.connectionHelp"))}
                error={connectionError}
              >
                {(control) => (
                  <Select value={connection} onValueChange={setConnection}>
                    <SelectTrigger {...control} className="max-w-md">
                      <SelectValue placeholder={intl.formatMessage(m("dns.owner.choose"))} />
                    </SelectTrigger>
                    <SelectContent>
                      {usable.map((c) => (
                        <SelectItem key={c.id} value={c.id}>
                          {c.spec.title}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                )}
              </Field>
            ) : (
              <div className="flex items-start gap-2">
                <Checkbox
                  id={`${formId}-empty`}
                  checked={empty}
                  onCheckedChange={(v) => setEmpty(v === true)}
                />
                <div className="flex flex-col gap-0.5">
                  <Label htmlFor={`${formId}-empty`}>
                    {intl.formatMessage(m("dns.newZone.empty"))}
                  </Label>
                  <p className="text-muted-foreground text-xs">
                    {intl.formatMessage(m("dns.newZone.emptyHelp"))}
                  </p>
                </div>
              </div>
            )}
          </Form>
          <DialogFooter>
            <Button variant="outline" onClick={onClose}>
              {intl.formatMessage(designMessages.cancel)}
            </Button>
            <Button type="submit" form={formId}>
              {intl.formatMessage(m("dns.action.preview"))}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      {change.dialog}
    </>
  );
}

/** Asks for an address block whose reverse zone this server serves. */
function ReverseZoneDialog({ onClose }: { onClose: () => void }) {
  const intl = useIntl();
  const api = useApi();
  const owner = useOwnerChoice();
  const change = useDnsChange();
  const [block, setBlock] = useState("");
  const [name, setName] = useState("");
  const [addresses, setAddresses] = useState(true);
  const [tried, setTried] = useState(false);
  const formId = useId();
  const blockError =
    tried && !validBlock(block) ? intl.formatMessage(m("dns.reverse.blockInvalid")) : undefined;
  const classless = classlessBlock(block);
  const nameError =
    tried && classless && name.trim() !== "" && !validZoneName(name)
      ? intl.formatMessage(m("dns.newZone.nameInvalid"))
      : undefined;

  const submit = (event: FormEvent) => {
    event.preventDefault();
    setTried(true);
    if (!validBlock(block) || !owner.scope || (classless && nameError)) {
      return;
    }
    const scope = owner.scope;
    const value = block.trim();
    const zone = classless ? cleanZoneName(name) : "";
    change.start({
      title: intl.formatMessage(m("dns.reverse.preview"), { block: value }),
      send: (options) =>
        createReverseZone(
          api,
          {
            scope,
            block: value,
            ...(zone ? { name: zone } : {}),
            ...(addresses ? { addresses } : {}),
          },
          options,
        ),
      onApplied: onClose,
    });
  };

  return (
    <>
      <Dialog open onOpenChange={(open) => !open && onClose()}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>{intl.formatMessage(m("dns.reverse.title"))}</DialogTitle>
            <DialogDescription>
              {intl.formatMessage(m("dns.reverse.description"))}
            </DialogDescription>
          </DialogHeader>
          <Form id={formId} className="flex flex-col gap-4" onSubmit={submit}>
            <Field
              label={intl.formatMessage(m("dns.reverse.block"))}
              description={intl.formatMessage(m("dns.reverse.blockHelp"))}
              error={blockError}
            >
              <Input
                value={block}
                onChange={(e) => setBlock(e.target.value)}
                placeholder="203.0.113.0/24"
                spellCheck={false}
                translate="no"
                className="max-w-md font-mono"
                autoFocus
              />
            </Field>
            {classless ? (
              <Field
                label={intl.formatMessage(m("dns.reverse.name"))}
                description={intl.formatMessage(m("dns.reverse.nameHelp"))}
                error={nameError}
              >
                <Input
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                  placeholder={classlessZone(block)}
                  spellCheck={false}
                  autoCapitalize="none"
                  translate="no"
                  className="max-w-md font-mono"
                />
              </Field>
            ) : null}
            <OwnerField
              owner={owner}
              label={intl.formatMessage(m("dns.owner.label"))}
              description={intl.formatMessage(m("dns.reverse.ownerHelp"))}
            />
            <div className="flex items-start gap-2">
              <Checkbox
                id={`${formId}-addresses`}
                checked={addresses}
                onCheckedChange={(v) => setAddresses(v === true)}
              />
              <div className="flex flex-col gap-0.5">
                <Label htmlFor={`${formId}-addresses`}>
                  {intl.formatMessage(m("dns.reverse.addresses"))}
                </Label>
                <p className="text-muted-foreground text-xs">
                  {intl.formatMessage(m("dns.reverse.addressesHelp"))}
                </p>
              </div>
            </div>
          </Form>
          <DialogFooter>
            <Button variant="outline" onClick={onClose}>
              {intl.formatMessage(designMessages.cancel)}
            </Button>
            <Button type="submit" form={formId}>
              {intl.formatMessage(m("dns.action.preview"))}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      {change.dialog}
    </>
  );
}

function Zones({ start }: { start?: "new" | "reverse" }) {
  const intl = useIntl();
  const navigate = useNavigate();
  const allowed = usePermission();
  const zones = useZones();
  const ownerName = useOwnerName();
  const { session } = useSession();
  const mayCreate = allowed("dns.zone.create");
  // Reverse zones cover the server's own address blocks, which only its
  // administrators add; the panel refuses anyone else's.
  const home = session?.user.home;
  const mayReverse = mayCreate && (!home || home.level === "server");
  const [dialog, setDialog] = useState<"new" | "reverse" | null>(
    start === "reverse" && !mayReverse ? null : (start ?? null),
  );
  useShowOnScreen({ kind: "dns.zone" });
  const close = () => {
    setDialog(null);
    if (start) {
      void navigate({ to: "/dns/zones", replace: true });
    }
  };

  const columns = useMemo<Column<Zone>[]>(
    () => [
      {
        id: "name",
        header: intl.formatMessage(m("dns.zones.columnZone")),
        value: (z) => z.spec.name,
        sortable: true,
        filter: "text",
        width: "minmax(14rem, 2fr)",
        cell: (z) => (
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <Link
              to={`/dns/zones/${z.id}`}
              className="truncate rounded-sm font-medium text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
              translate="no"
            >
              {z.spec.name}
            </Link>
            {isReverseZone(z.spec.name) ? (
              <Badge variant="outline">{intl.formatMessage(m("dns.zones.reverse"))}</Badge>
            ) : null}
            {z.spec.mode === "external" ? (
              <Badge variant="info">
                {z.status?.provider ?? intl.formatMessage(m("dns.mode.external"))}
              </Badge>
            ) : null}
          </div>
        ),
      },
      {
        id: "records",
        header: intl.formatMessage(m("dns.zones.columnRecords")),
        value: (z) => z.status?.records ?? 0,
        sortable: true,
        align: "end",
        width: "minmax(6rem, auto)",
        cell: (z) => intl.formatNumber(z.status?.records ?? 0),
      },
      {
        id: "dnssec",
        header: intl.formatMessage(m("dns.zones.columnDnssec")),
        value: (z) =>
          z.status?.dnssec?.waiting ? "waiting" : z.status?.dnssec?.signed ? "signed" : "off",
        sortable: true,
        filter: {
          options: ["signed", "waiting", "off"].map((v) => ({
            value: v,
            label: intl.formatMessage(m("dns.zones.dnssecState"), { state: v }),
          })),
        },
        cell: (z) => <SigningBadge zone={z} />,
      },
      {
        id: "owner",
        header: intl.formatMessage(m("dns.zones.columnOwner")),
        value: (z) => ownerName(z.scope),
        sortable: true,
        filter: "text",
      },
      {
        id: "state",
        header: intl.formatMessage(m("dns.zones.columnState")),
        value: (z) => phaseOf(z),
        sortable: true,
        filter: {
          options: phases.map((p) => ({
            value: p,
            label: intl.formatMessage(m("dns.zones.phase"), { phase: p }),
          })),
        },
        cell: (z) => <ZoneState zone={z} />,
      },
    ],
    [intl, ownerName],
  );

  const list = (zones.data ?? []).filter((z) => !z.deletedAt);
  return (
    <div className="mx-auto flex max-w-6xl flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex min-w-0 flex-col gap-1">
          <h1 className="font-semibold text-2xl">{intl.formatMessage(m("dns.zones.title"))}</h1>
          <p className="max-w-2xl text-muted-foreground">
            {intl.formatMessage(m("dns.zones.description"))}
          </p>
        </div>
        <div className="flex flex-wrap gap-2">
          {mayCreate ? (
            <>
              {/* With no zones, adding or importing one is the empty list's step. */}
              {zones.isError || list.length > 0 ? (
                <>
                  <Button aria-haspopup="dialog" onClick={() => setDialog("new")}>
                    <Plus aria-hidden="true" />
                    {intl.formatMessage(m("dns.zones.add"))}
                  </Button>
                  <Button variant="outline" asChild>
                    <Link to="/dns/import">
                      <FileInput aria-hidden="true" />
                      {intl.formatMessage(m("dns.zones.import"))}
                    </Link>
                  </Button>
                </>
              ) : null}
              {mayReverse ? (
                <Button
                  aria-haspopup="dialog"
                  variant="outline"
                  onClick={() => setDialog("reverse")}
                >
                  {intl.formatMessage(m("dns.zones.addReverse"))}
                </Button>
              ) : null}
            </>
          ) : null}
          {allowed("dns.settings.read") ? (
            <Button variant="ghost" asChild>
              <Link to="/settings/dns/server">
                <Settings aria-hidden="true" />
                {intl.formatMessage(m("dns.zones.settings"))}
              </Link>
            </Button>
          ) : null}
        </div>
      </header>
      {start === "reverse" && !mayReverse ? (
        <Alert tone="info" title={intl.formatMessage(m("dns.zones.reverseAdmins"))}>
          {intl.formatMessage(m("dns.zones.reverseAdminsHelp"))}
        </Alert>
      ) : null}
      {zones.isError ? (
        <ErrorState
          title={intl.formatMessage(m("dns.zones.failed"))}
          error={zones.error}
          onRetry={() => void zones.refetch()}
        />
      ) : (
        <DataTable
          id="dns.zones"
          label={intl.formatMessage(m("dns.zones.title"))}
          rows={list}
          rowKey={(z) => z.id}
          columns={columns}
          loading={zones.isPending}
          empty={
            <EmptyState
              icon={Globe}
              title={intl.formatMessage(m("dns.zones.empty"))}
              description={intl.formatMessage(m("dns.zones.emptyHelp"))}
              {...(mayCreate
                ? {
                    action: (
                      <>
                        <Button aria-haspopup="dialog" onClick={() => setDialog("new")}>
                          <Plus aria-hidden="true" />
                          {intl.formatMessage(m("dns.zones.add"))}
                        </Button>
                        <Button variant="outline" asChild>
                          <Link to="/dns/import">{intl.formatMessage(m("dns.zones.import"))}</Link>
                        </Button>
                      </>
                    ),
                  }
                : {})}
            />
          }
        />
      )}
      {dialog === "new" ? <NewZoneDialog onClose={close} /> : null}
      {dialog === "reverse" ? <ReverseZoneDialog onClose={close} /> : null}
    </div>
  );
}

/** The zones the person can see. */
export default function ZonesScreen() {
  return (
    <DnsScreen>
      <Zones />
    </DnsScreen>
  );
}

/** The zones, with the dialog that adds one open. */
export function NewZoneScreen() {
  return (
    <DnsScreen>
      <Zones start="new" />
    </DnsScreen>
  );
}

/** The zones, with the dialog that adds a reverse zone open. */
export function ReverseZoneScreen() {
  return (
    <DnsScreen>
      <Zones start="reverse" />
    </DnsScreen>
  );
}

// The settings page and the account tab come with the zones list, so the
// shell names fewer chunks for the module before its first screen.
export { default as DnsSettingsPage } from "../settings/dns";
export { default as AccountZonesTab } from "../tabs/account-zones";
