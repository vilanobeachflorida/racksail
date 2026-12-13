import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { Activity, Plus } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { createResource } from "@/app/screens/resources/api";
import { newResourceID } from "@/app/screens/resources/ids";
import { useResourceList } from "@/app/screens/resources/queries";
import { When } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import {
  type CapacityTestSpec,
  type CapacityTestStatus,
  partsOf,
  paths,
  type SiteSummary,
  usePerformanceKinds,
  useSites,
} from "./api";
import { PerformanceMessages } from "./catalog";
import { m, useChange } from "./parts";

/** The settings a new test starts from, the module's own defaults. */
const defaults = {
  maxConcurrency: 50,
  steps: 5,
  stepSeconds: 15,
  latencyMs: 1000,
  errorPercent: 2,
};

/** The numbers a test takes, with the bounds the module holds them to. */
const bounds = {
  maxConcurrency: { min: 1, max: 500 },
  steps: { min: 1, max: 12 },
  stepSeconds: { min: 5, max: 120 },
  latencyMs: { min: 1, max: 60000 },
  errorPercent: { min: 0, max: 100 },
} as const;

type Numbers = typeof defaults;

/**
 * The capacity tests of the person's sites, the most each answered well,
 * and a form for a new one.
 */
function Capacity() {
  const intl = useIntl();
  const format = useFormat();
  const allowed = usePermission();
  const search = useSearch({ strict: false }) as { new?: unknown };
  const [adding, setAdding] = useState(search.new === "1" || search.new === 1);
  const kinds = usePerformanceKinds();
  const tests = useResourceList(kinds.capacityTest);
  const sites = useSites();
  const items = (tests.data?.items ?? []).filter((r) => !r.deletedAt);
  const nameOf = (id: string) => sites.sites.find((s) => s.id === id)?.name ?? id;
  const canCreate = allowed("performance.capacity_test.create");
  return (
    <div className="mx-auto flex max-w-5xl flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">
            {intl.formatMessage(m("performance.capacity.title"))}
          </h1>
          <p className="text-muted-foreground">
            {intl.formatMessage(m("performance.capacity.description"))}
          </p>
        </div>
        {canCreate && !adding ? (
          <Button aria-expanded={false} onClick={() => setAdding(true)}>
            <Plus aria-hidden="true" />
            {intl.formatMessage(m("performance.capacity.new"))}
          </Button>
        ) : null}
      </header>
      {canCreate && adding ? (
        sites.isPending ? (
          <Skeleton className="h-48 w-full" />
        ) : (
          <NewTest sites={sites.sites} onCancel={() => setAdding(false)} />
        )
      ) : null}
      {kinds.isPending || tests.isPending ? (
        <Skeleton className="h-48 w-full" />
      ) : tests.isError ? (
        <ErrorState
          title={intl.formatMessage(m("performance.capacity.loadFailed"))}
          error={tests.error}
          onRetry={() => void tests.refetch()}
        />
      ) : items.length === 0 ? (
        adding ? null : (
          <EmptyState
            icon={Activity}
            title={intl.formatMessage(m("performance.capacity.none"))}
            description={intl.formatMessage(m("performance.capacity.noneHelp"))}
          />
        )
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("performance.capacity.site"))}</TableHead>
              <TableHead>{intl.formatMessage(m("performance.capacity.page"))}</TableHead>
              <TableHead className="text-end">
                {intl.formatMessage(m("performance.capacity.capacity"))}
              </TableHead>
              <TableHead>{intl.formatMessage(m("performance.capacity.lastRun"))}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {items.map((r) => {
              const { spec, status } = partsOf<CapacityTestSpec, CapacityTestStatus>(r);
              return (
                <TableRow key={r.id}>
                  <TableCell>
                    <Link to={paths.capacityTest(r.id)} className="font-medium hover:underline">
                      <span translate="no">{nameOf(spec.site)}</span>
                    </Link>
                  </TableCell>
                  <TableCell>
                    <code translate="no" className="font-mono text-xs">
                      {spec.host ? `${spec.host}${spec.path || "/"}` : spec.path || "/"}
                    </code>
                  </TableCell>
                  <TableCell className="text-end tabular-nums">
                    {status.last
                      ? intl.formatMessage(m("performance.capacity.rps"), {
                          value: format.number(status.last.capacityRps, {
                            maximumFractionDigits: 1,
                          }),
                        })
                      : format.none}
                  </TableCell>
                  <TableCell className="text-muted-foreground">
                    {status.last ? (
                      <When time={status.last.finished} />
                    ) : (
                      intl.formatMessage(m("performance.capacity.never"))
                    )}
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      )}
    </div>
  );
}

/** A form for a new capacity test of one of the person's sites. */
function NewTest({ sites, onCancel }: { sites: readonly SiteSummary[]; onCancel: () => void }) {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const kinds = usePerformanceKinds();
  const [id] = useState(() => newResourceID("perfload"));
  const [site, setSite] = useState(sites.length === 1 ? (sites[0]?.id ?? "") : "");
  const [host, setHost] = useState("");
  const [path, setPath] = useState("/");
  const [numbers, setNumbers] = useState<Record<keyof Numbers, string>>({
    maxConcurrency: String(defaults.maxConcurrency),
    steps: String(defaults.steps),
    stepSeconds: String(defaults.stepSeconds),
    latencyMs: String(defaults.latencyMs),
    errorPercent: String(defaults.errorPercent),
  });
  const change = useChange({ onApplied: () => void navigate({ to: paths.capacityTest(id) }) });
  const chosen = sites.find((s) => s.id === site);
  if (sites.length === 0) {
    return (
      <EmptyState
        icon={Activity}
        title={intl.formatMessage(m("performance.capacity.noSites"))}
        description={intl.formatMessage(m("performance.capacity.noSitesHelp"))}
      />
    );
  }
  const problems: Partial<Record<keyof Numbers | "path", string>> = {};
  for (const key of Object.keys(bounds) as (keyof Numbers)[]) {
    const n = Number(numbers[key]);
    const b = bounds[key];
    if (numbers[key].trim() === "" || !Number.isInteger(n) || n < b.min || n > b.max) {
      problems[key] = intl.formatMessage(m("performance.capacity.between"), {
        min: b.min,
        max: b.max,
      });
    }
  }
  if (path !== "" && (!path.startsWith("/") || /\s/.test(path))) {
    problems.path = intl.formatMessage(m("performance.capacity.pathInvalid"));
  }
  const ready = chosen !== undefined && Object.keys(problems).length === 0;
  const numberField = (key: keyof Numbers, label: string, help?: string) => (
    <Field key={key} label={label} {...(help ? { description: help } : {})} error={problems[key]}>
      {(control) => (
        <Input
          {...control}
          type="number"
          inputMode="numeric"
          min={bounds[key].min}
          max={bounds[key].max}
          value={numbers[key]}
          onChange={(e) => setNumbers((v) => ({ ...v, [key]: e.target.value }))}
          className="max-w-32 tabular-nums"
        />
      )}
    </Field>
  );
  return (
    <Card aria-labelledby="new-capacity-test">
      <CardHeader>
        <CardTitle id="new-capacity-test" className="text-base">
          {intl.formatMessage(m("performance.capacity.newTitle"))}
        </CardTitle>
      </CardHeader>
      <CardContent>
        <Form
          className="flex flex-col gap-4"
          onSubmit={(e) => {
            e.preventDefault();
            const kind = kinds.capacityTest;
            if (!ready || !kind || !chosen) {
              return;
            }
            const spec: CapacityTestSpec = {
              site: chosen.id,
              ...(host ? { host } : {}),
              ...(path && path !== "/" ? { path } : {}),
              maxConcurrency: Number(numbers.maxConcurrency),
              steps: Number(numbers.steps),
              stepSeconds: Number(numbers.stepSeconds),
              latencyMs: Number(numbers.latencyMs),
              errorPercent: Number(numbers.errorPercent),
            };
            change.start(
              intl.formatMessage(m("performance.capacity.createTitle"), { site: chosen.name }),
              intl.formatMessage(m("performance.capacity.createHelp")),
              {
                send: (options) =>
                  createResource(
                    api,
                    kind,
                    { id, spec, ...(chosen.scope ? { scope: chosen.scope } : {}) },
                    options,
                  ),
              },
            );
          }}
        >
          <Field label={intl.formatMessage(m("performance.capacity.site"))}>
            {(control) => (
              <Select
                value={site}
                onValueChange={(v) => {
                  setSite(v);
                  setHost("");
                }}
              >
                <SelectTrigger {...control} className="max-w-md">
                  <SelectValue
                    placeholder={intl.formatMessage(m("performance.capacity.chooseSite"))}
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
          {chosen && chosen.hosts.length > 1 ? (
            <Field
              label={intl.formatMessage(m("performance.capacity.host"))}
              description={intl.formatMessage(m("performance.capacity.hostHelp"))}
            >
              {(control) => (
                <Select
                  value={host || "main"}
                  onValueChange={(v) => setHost(v === "main" ? "" : v)}
                >
                  <SelectTrigger {...control} className="max-w-md">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="main">
                      {intl.formatMessage(m("performance.capacity.mainHost"))}
                    </SelectItem>
                    {chosen.hosts.map((h) => (
                      <SelectItem key={h} value={h}>
                        <span translate="no">{h}</span>
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              )}
            </Field>
          ) : null}
          <Field
            label={intl.formatMessage(m("performance.capacity.path"))}
            description={intl.formatMessage(m("performance.capacity.pathHelp"))}
            error={problems.path}
          >
            {(control) => (
              <Input
                {...control}
                value={path}
                onChange={(e) => setPath(e.target.value.trim())}
                spellCheck={false}
                translate="no"
                className="max-w-md font-mono"
              />
            )}
          </Field>
          <div className="grid gap-4 sm:grid-cols-2">
            {numberField(
              "maxConcurrency",
              intl.formatMessage(m("performance.capacity.maxConcurrency")),
              intl.formatMessage(m("performance.capacity.maxConcurrencyHelp")),
            )}
            {numberField("steps", intl.formatMessage(m("performance.capacity.steps")))}
            {numberField("stepSeconds", intl.formatMessage(m("performance.capacity.stepSeconds")))}
            {numberField(
              "latencyMs",
              intl.formatMessage(m("performance.capacity.latency")),
              intl.formatMessage(m("performance.capacity.latencyHelp")),
            )}
            {numberField("errorPercent", intl.formatMessage(m("performance.capacity.errors")))}
          </div>
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("performance.capacity.notice"))}
          </p>
          <div className="flex flex-wrap gap-2">
            <Button type="submit" disabled={!ready}>
              {intl.formatMessage(m("performance.capacity.create"))}
            </Button>
            <Button type="button" variant="ghost" onClick={onCancel}>
              {intl.formatMessage(m("performance.capacity.cancel"))}
            </Button>
          </div>
        </Form>
        {change.dialog}
      </CardContent>
    </Card>
  );
}

export default function PerformanceCapacity() {
  return (
    <PerformanceMessages>
      <Capacity />
    </PerformanceMessages>
  );
}
