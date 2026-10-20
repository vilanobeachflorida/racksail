import { Eraser } from "lucide-react";
import { type FormEvent, useEffect, useId, useState } from "react";
import { useIntl } from "react-intl";
import { useResourceUpdates } from "@/app/settings/live";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Switch } from "@/design/components/ui/choice";
import { Field, Label } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import {
  EmptyState,
  ErrorState,
  StatTile,
} from "@/design/components/ui/states";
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
  builderKey,
  type Cache,
  type CacheSpec,
  cleanCache,
  saveCache,
  useCache,
} from "../api";
import { withBuilderMessages } from "../catalog";
import { ChangeDialog, useChange } from "../change";
import { type Runtime, runtimes, shortHash } from "../editor";
import { m } from "../messages";

const defaults: CacheSpec = { keepUnusedDays: 14, keepRootsDays: 30 };

/** The build cache: how long builds nothing uses stay, where prebuilt bundles come from, the limits of builds, and what the cache holds. */
function CacheSettings() {
  const intl = useIntl();
  const cache = useCache();
  useResourceUpdates(["builder.cache", "builder.recipe"], [builderKey]);
  if (cache.isPending) {
    return (
      <div className="flex flex-col gap-3" aria-busy="true">
        <Skeleton className="h-48" />
        <Skeleton className="h-32" />
      </div>
    );
  }
  if (cache.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("builder.cache.failed"))}
        error={cache.error}
        onRetry={() => void cache.refetch()}
      />
    );
  }
  return (
    <div className="flex flex-col gap-6">
      <SettingsCard cache={cache.data} />
      <Contents cache={cache.data} />
    </div>
  );
}

function SettingsCard({ cache }: { cache: Cache | null }) {
  const intl = useIntl();
  const api = useApi();
  const ids = useId();
  const change = useChange();
  const [spec, setSpec] = useState<CacheSpec>(cache?.spec ?? defaults);
  useEffect(() => {
    setSpec(cache?.spec ?? defaults);
  }, [cache?.spec]);
  const number = (key: keyof CacheSpec) => ({
    type: "number" as const,
    min: 0,
    inputMode: "numeric" as const,
    value: String(spec[key] ?? 0),
    onChange: (e: { target: { value: string } }) =>
      setSpec({ ...spec, [key]: Number(e.target.value) || 0 }),
  });
  const submit = (event: FormEvent) => {
    event.preventDefault();
    void change.preview(saveCache(api, cache, spec));
  };
  return (
    <Card aria-labelledby={`${ids}-title`}>
      <form onSubmit={submit}>
        <CardHeader>
          <CardTitle id={`${ids}-title`}>
            {intl.formatMessage(m("builder.cache.title"))}
          </CardTitle>
          <CardDescription>
            {intl.formatMessage(m("builder.cache.intro"))}
          </CardDescription>
        </CardHeader>
        <CardContent className="grid gap-4 sm:grid-cols-2">
          <Field
            label={intl.formatMessage(m("builder.cache.keepUnused"))}
            description={intl.formatMessage(m("builder.cache.keepUnusedHelp"))}
          >
            <Input {...number("keepUnusedDays")} />
          </Field>
          <Field
            label={intl.formatMessage(m("builder.cache.keepRoots"))}
            description={intl.formatMessage(m("builder.cache.keepRootsHelp"))}
          >
            <Input {...number("keepRootsDays")} />
          </Field>
          <Field
            label={intl.formatMessage(m("builder.cache.maxSize"))}
            description={intl.formatMessage(m("builder.cache.maxSizeHelp"))}
          >
            <Input {...number("maxSizeGB")} />
          </Field>
          <Field
            label={intl.formatMessage(m("builder.cache.registry"))}
            description={intl.formatMessage(m("builder.cache.registryHelp"))}
          >
            <Input
              value={spec.registry ?? ""}
              translate="no"
              placeholder="ghcr.io/vilanobeachflorida/racksail/runtimes"
              onChange={(e) => setSpec({ ...spec, registry: e.target.value })}
            />
          </Field>
          <div className="flex items-start gap-3 sm:col-span-2">
            <Switch
              id={`${ids}-local`}
              checked={spec.localOnly ?? false}
              onCheckedChange={(on) => setSpec({ ...spec, localOnly: on })}
              aria-describedby={`${ids}-local-help`}
            />
            <div className="flex flex-col gap-1">
              <Label htmlFor={`${ids}-local`}>
                {intl.formatMessage(m("builder.cache.localOnly"))}
              </Label>
              <p
                id={`${ids}-local-help`}
                className="text-muted-foreground text-xs"
              >
                {intl.formatMessage(m("builder.cache.localOnlyHelp"))}
              </p>
            </div>
          </div>
          <Field
            label={intl.formatMessage(m("builder.cache.jobs"))}
            description={intl.formatMessage(m("builder.cache.jobsHelp"))}
          >
            <Input {...number("buildJobs")} />
          </Field>
          <Field
            label={intl.formatMessage(m("builder.cache.memory"))}
            description={intl.formatMessage(m("builder.cache.memoryHelp"))}
          >
            <Input {...number("buildMemoryMB")} />
          </Field>
          <Field
            label={intl.formatMessage(m("builder.cache.minutes"))}
            description={intl.formatMessage(m("builder.cache.minutesHelp"))}
          >
            <Input {...number("buildMinutes")} />
          </Field>
          <Field
            label={intl.formatMessage(m("builder.cache.atOnce"))}
            description={intl.formatMessage(m("builder.cache.atOnceHelp"))}
          >
            <Input {...number("buildsAtOnce")} max={2} />
          </Field>
        </CardContent>
        <CardFooter className="justify-end">
          <Button type="submit" busy={change.busy}>
            {intl.formatMessage(m("builder.cache.save"))}
          </Button>
        </CardFooter>
      </form>
      <ChangeDialog change={change} />
    </Card>
  );
}

function Contents({ cache }: { cache: Cache | null }) {
  const intl = useIntl();
  const api = useApi();
  const f = useFormat();
  const change = useChange();
  const st = cache?.status;
  const bundles = st?.bundles ?? [];
  const roots = st?.roots ?? [];
  const sources = st?.sources ?? [];
  return (
    <Card aria-labelledby="builder-cache-contents">
      <CardHeader>
        <CardTitle id="builder-cache-contents">
          {intl.formatMessage(m("builder.cache.contents"))}
        </CardTitle>
        <CardDescription>
          {st?.lastCleanup
            ? intl.formatMessage(m("builder.cache.lastCleanup"), {
                when: f.relative(new Date(st.lastCleanup)),
                freed: f.bytes(st.freed ?? 0),
              })
            : intl.formatMessage(m("builder.cache.noCleanup"))}
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-6">
        {!cache ? (
          <EmptyState
            title={intl.formatMessage(m("builder.cache.defaults"))}
            description={intl.formatMessage(m("builder.cache.defaultsHelp"))}
          />
        ) : (
          <>
            <div className="grid gap-4 sm:grid-cols-4">
              <StatTile
                label={intl.formatMessage(m("builder.cache.size"))}
                value={f.bytes(st?.bytes ?? 0)}
              />
              <StatTile
                label={intl.formatMessage(m("builder.cache.builds"))}
                value={intl.formatNumber(bundles.length)}
              />
              <StatTile
                label={intl.formatMessage(m("builder.cache.roots"))}
                value={intl.formatNumber(roots.length)}
              />
              <StatTile
                label={intl.formatMessage(m("builder.cache.sources"))}
                value={intl.formatNumber(sources.length)}
              />
            </div>
            {bundles.length > 0 ? (
              <Table aria-label={intl.formatMessage(m("builder.cache.builds"))}>
                <TableHeader>
                  <TableRow>
                    <TableHead>
                      {intl.formatMessage(m("builder.builds.recipe"))}
                    </TableHead>
                    <TableHead>
                      {intl.formatMessage(m("builder.builds.hash"))}
                    </TableHead>
                    <TableHead>
                      {intl.formatMessage(m("builder.recipe.size"))}
                    </TableHead>
                    <TableHead>
                      {intl.formatMessage(m("builder.cache.lastUsed"))}
                    </TableHead>
                    <TableHead>
                      {intl.formatMessage(m("builder.cache.inUse"))}
                    </TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {bundles.map((b) => (
                    <TableRow key={b.path}>
                      <TableCell>
                        {intl.formatMessage(m("builder.recipe.name"), {
                          runtime: runtimes.includes(b.runtime as Runtime)
                            ? intl.formatMessage(
                                m(`builder.runtime.${b.runtime as Runtime}`),
                              )
                            : b.runtime,
                          version: b.version,
                        })}
                      </TableCell>
                      <TableCell>
                        <code className="font-mono text-xs" translate="no">
                          {shortHash(b.hash)}
                        </code>
                      </TableCell>
                      <TableCell>{f.bytes(b.size)}</TableCell>
                      <TableCell>
                        {b.lastUsed ? f.relative(new Date(b.lastUsed)) : ""}
                      </TableCell>
                      <TableCell>
                        {intl.formatMessage(
                          b.inUse
                            ? m("builder.cache.yes")
                            : b.running
                              ? m("builder.cache.running")
                              : m("builder.cache.no"),
                        )}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            ) : null}
            {roots.length > 0 ? (
              <Table aria-label={intl.formatMessage(m("builder.cache.roots"))}>
                <TableHeader>
                  <TableRow>
                    <TableHead>
                      {intl.formatMessage(m("builder.cache.root"))}
                    </TableHead>
                    <TableHead>
                      {intl.formatMessage(m("builder.recipe.size"))}
                    </TableHead>
                    <TableHead>
                      {intl.formatMessage(m("builder.cache.created"))}
                    </TableHead>
                    <TableHead>
                      {intl.formatMessage(m("builder.cache.lastUsed"))}
                    </TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {roots.map((r) => (
                    <TableRow key={r.name}>
                      <TableCell>
                        <code className="font-mono text-xs" translate="no">
                          {r.name}
                        </code>
                      </TableCell>
                      <TableCell>{r.size ? f.bytes(r.size) : ""}</TableCell>
                      <TableCell>{f.relative(new Date(r.created))}</TableCell>
                      <TableCell>
                        {r.lastUsed ? f.relative(new Date(r.lastUsed)) : ""}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            ) : null}
          </>
        )}
      </CardContent>
      {cache ? (
        <CardFooter className="justify-end">
          <Button
            variant="outline"
            busy={change.busy}
            onClick={() => void change.preview(cleanCache(api, cache.id, true))}
          >
            <Eraser aria-hidden="true" />
            {intl.formatMessage(m("builder.cache.clean"))}
          </Button>
        </CardFooter>
      ) : null}
      <ChangeDialog change={change} />
    </Card>
  );
}

export default withBuilderMessages(CacheSettings);
