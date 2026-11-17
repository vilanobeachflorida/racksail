import { SlidersHorizontal } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { deleteResource } from "@/app/screens/resources/api";
import { useResourceList } from "@/app/screens/resources/queries";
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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import {
  installPreset,
  type PresetSpec,
  type PresetStatus,
  partsOf,
  type ShippedPreset,
  type SiteSummary,
  useAppPresets,
  usePerformanceKinds,
  useSites,
} from "./api";
import { PerformanceMessages } from "./catalog";
import { m, messageOr, useChange } from "./parts";

/**
 * The app presets: the measured settings the module ships for WordPress,
 * WooCommerce, Laravel and Magento, applying one to a site, and those
 * applied, which removing puts back.
 */
function Presets() {
  const intl = useIntl();
  const allowed = usePermission();
  const sites = useSites();
  const php = sites.sites.filter((s) => s.php);
  // Who sees only one account's sites reads the presets as that account.
  const account = php.find((s) => s.scope?.level === "account")?.scope?.id;
  const presets = useAppPresets(account, !sites.isPending);
  return (
    <div className="mx-auto flex max-w-5xl flex-col gap-8">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">
          {intl.formatMessage(m("performance.presets.title"))}
        </h1>
        <p className="text-muted-foreground">
          {intl.formatMessage(m("performance.presets.description"))}
        </p>
      </header>
      <section aria-labelledby="presets-shipped" className="flex flex-col gap-3">
        <h2 id="presets-shipped" className="font-semibold text-lg">
          {intl.formatMessage(m("performance.presets.shipped"))}
        </h2>
        {sites.isPending || presets.isPending ? (
          <Skeleton className="h-64 w-full" />
        ) : presets.isError ? (
          <ErrorState
            title={intl.formatMessage(m("performance.presets.loadFailed"))}
            error={presets.error}
            onRetry={() => void presets.refetch()}
          />
        ) : (
          <div className="grid gap-4 md:grid-cols-2">
            {presets.data.map((p) => (
              <PresetCard
                key={p.id}
                preset={p}
                sites={php}
                canApply={allowed("performance.preset.create")}
              />
            ))}
          </div>
        )}
      </section>
      <Applied sites={sites.sites} />
    </div>
  );
}

/** One preset: what it gives a site and why, and applying it to one. */
function PresetCard({
  preset: p,
  sites,
  canApply,
}: {
  preset: ShippedPreset;
  sites: readonly SiteSummary[];
  canApply: boolean;
}) {
  const intl = useIntl();
  const api = useApi();
  const format = useFormat();
  const change = useChange();
  const [site, setSite] = useState("");
  const chosen = sites.find((s) => s.id === site);
  const titleId = `preset-${p.id}`;
  const rows: [string, string][] = [];
  if (p.php.workers) {
    rows.push([intl.formatMessage(m("performance.presets.workers")), format.number(p.php.workers)]);
  }
  if (p.php.memoryLimitMB) {
    rows.push([
      intl.formatMessage(m("performance.presets.memoryLimit")),
      format.bytes(p.php.memoryLimitMB * 1024 * 1024, { binary: true }),
    ]);
  }
  if (p.php.opcacheMB) {
    rows.push([
      intl.formatMessage(m("performance.presets.opcache")),
      format.bytes(p.php.opcacheMB * 1024 * 1024, { binary: true }),
    ]);
  }
  if (p.php.maxExecutionSeconds) {
    rows.push([
      intl.formatMessage(m("performance.presets.maxExecution")),
      format.duration(p.php.maxExecutionSeconds),
    ]);
  }
  if (p.php.uploadMaxMB) {
    rows.push([
      intl.formatMessage(m("performance.presets.uploadMax")),
      format.bytes(p.php.uploadMaxMB * 1024 * 1024, { binary: true }),
    ]);
  }
  rows.push([
    intl.formatMessage(m("performance.presets.pageCache")),
    p.pageCache.enabled
      ? intl.formatMessage(m("performance.presets.pageCacheOn"), {
          ttl: format.duration(p.pageCache.ttlSeconds ?? 0),
        })
      : intl.formatMessage(m("performance.presets.pageCacheOff")),
  ]);
  return (
    <Card aria-labelledby={titleId}>
      <CardHeader>
        <CardTitle id={titleId} className="text-base">
          {p.name}
        </CardTitle>
        <CardDescription>{p.summary}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm">
          {rows.map(([label, value]) => (
            <div key={label} className="contents">
              <dt className="text-muted-foreground">{label}</dt>
              <dd className="tabular-nums">{value}</dd>
            </div>
          ))}
        </dl>
        {p.description ? <p className="text-muted-foreground text-sm">{p.description}</p> : null}
        {canApply ? (
          sites.length === 0 ? (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("performance.presets.noSites"))}
            </p>
          ) : (
            <div className="flex flex-wrap items-end gap-2">
              <Field
                label={intl.formatMessage(m("performance.presets.site"))}
                className="min-w-48 flex-1"
              >
                {(control) => (
                  <Select value={site} onValueChange={setSite}>
                    <SelectTrigger {...control}>
                      <SelectValue
                        placeholder={intl.formatMessage(m("performance.presets.chooseSite"))}
                      />
                    </SelectTrigger>
                    <SelectContent>
                      {sites.map((s) => (
                        <SelectItem key={s.id} value={s.id}>
                          <span translate="no">{s.name}</span>
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                )}
              </Field>
              <Button
                disabled={!chosen}
                onClick={() => {
                  if (!chosen) {
                    return;
                  }
                  change.start(
                    intl.formatMessage(m("performance.presets.applyTitle"), {
                      preset: p.name,
                      site: chosen.name,
                    }),
                    intl.formatMessage(m("performance.presets.applyHelp")),
                    { send: (options) => installPreset(api, p.id, chosen, options) },
                  );
                }}
              >
                {intl.formatMessage(m("performance.presets.apply"))}
              </Button>
            </div>
          )
        ) : null}
      </CardContent>
      {change.dialog}
    </Card>
  );
}

/** The presets applied to sites, what the account held back, and removing one. */
function Applied({ sites }: { sites: readonly SiteSummary[] }) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const kinds = usePerformanceKinds();
  const list = useResourceList(kinds.preset);
  const change = useChange();
  const items = (list.data?.items ?? []).filter((r) => !r.deletedAt);
  const nameOf = (id: string) => sites.find((s) => s.id === id)?.name ?? id;
  return (
    <section aria-labelledby="presets-applied" className="flex flex-col gap-3">
      <h2 id="presets-applied" className="font-semibold text-lg">
        {intl.formatMessage(m("performance.presets.applied"))}
      </h2>
      {kinds.isPending || list.isPending ? (
        <Skeleton className="h-24 w-full" />
      ) : list.isError ? (
        <ErrorState
          title={intl.formatMessage(m("performance.presets.appliedFailed"))}
          error={list.error}
          onRetry={() => void list.refetch()}
        />
      ) : items.length === 0 ? (
        <EmptyState
          icon={SlidersHorizontal}
          title={intl.formatMessage(m("performance.presets.none"))}
          description={intl.formatMessage(m("performance.presets.noneHelp"))}
        />
      ) : (
        <ul className="flex flex-col divide-y divide-border rounded-lg border border-border">
          {items.map((r) => {
            const { spec, status } = partsOf<PresetSpec, PresetStatus>(r);
            const app = messageOr(
              intl,
              `performance.kinds.preset.values.app.${spec.app}`,
              spec.app,
            );
            const site = nameOf(spec.site);
            return (
              <li key={r.id} className="flex flex-wrap items-center justify-between gap-3 p-3">
                <div className="flex min-w-0 flex-col gap-1">
                  <span className="font-medium">
                    {intl.formatMessage(m("performance.presets.on"), { app, site })}
                  </span>
                  {(status.heldBack ?? []).length > 0 ? (
                    <span className="flex flex-wrap items-center gap-1 text-muted-foreground text-sm">
                      {intl.formatMessage(m("performance.presets.heldBack"))}
                      {(status.heldBack ?? []).map((h) => (
                        <Badge key={h} variant="outline">
                          {messageOr(intl, `performance.setting.${h}`, h)}
                        </Badge>
                      ))}
                    </span>
                  ) : null}
                </div>
                {allowed("performance.preset.delete") && kinds.preset ? (
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => {
                      const kind = kinds.preset;
                      if (!kind) {
                        return;
                      }
                      change.start(
                        intl.formatMessage(m("performance.presets.removeTitle"), { app, site }),
                        intl.formatMessage(m("performance.presets.removeHelp")),
                        { send: (options) => deleteResource(api, kind, r.id, r.revision, options) },
                      );
                    }}
                  >
                    {intl.formatMessage(m("performance.presets.remove"))}
                  </Button>
                ) : null}
              </li>
            );
          })}
        </ul>
      )}
      {change.dialog}
    </section>
  );
}

export default function PerformancePresets() {
  return (
    <PerformanceMessages>
      <Presets />
    </PerformanceMessages>
  );
}
