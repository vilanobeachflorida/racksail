import { Link } from "@tanstack/react-router";
import { Database, Zap } from "lucide-react";
import { type FormEvent, useId, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { updateResource } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { DialogFooter } from "@/design/components/ui/dialog";
import { Alert, Badge } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import { EmptyState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { type Sender, useStorageChange } from "./change";
import { cachePools, type Pool, type PoolSpec, type Schedule, usePools } from "./data";
import { m } from "./ids";
import {
  base,
  Fact,
  Facts,
  Gate,
  HealthDot,
  ScreenHeader,
  StorageScreen,
  TypeBadge,
} from "./parts";

const timePattern = /^([01][0-9]|2[0-3]):[0-5][0-9]$/;
const weekdays = ["mon", "tue", "wed", "thu", "fri", "sat", "sun"] as const;

/** When a schedule runs, in a sentence. */
export function ScheduleText({ schedule }: { schedule: Schedule | undefined }) {
  const intl = useIntl();
  if (!schedule) {
    return <>{intl.formatMessage(m("storage.schedule.default"))}</>;
  }
  return (
    <>
      {intl.formatMessage(m("storage.schedule.text"), {
        every: schedule.every,
        at: schedule.at ?? "03:00",
        weekday: schedule.weekday ?? "sun",
        day: schedule.day ?? 1,
      })}
    </>
  );
}

/** Asks which pool caches a parity pool, and when its mover runs. */
function CacheForm({
  pool,
  choices,
  send,
  preview,
  busy,
}: {
  pool: Pool;
  choices: Pool[];
  send: (cache: NonNullable<PoolSpec["cache"]>) => Sender;
  preview: (send: Sender) => void;
  busy: boolean;
}) {
  const intl = useIntl();
  const f = useFormat();
  const id = useId();
  const current = pool.spec.cache;
  const [cache, setCache] = useState(current?.pool ?? choices[0]?.id ?? "");
  const [every, setEvery] = useState<Schedule["every"]>(current?.move.every ?? "daily");
  const [at, setAt] = useState(current?.move.at ?? "03:40");
  const [weekday, setWeekday] = useState<string>(current?.move.weekday ?? "sun");
  const [minFree, setMinFree] = useState(String(current?.minFreeGB ?? 20));
  const timeOK = every === "hourly" || timePattern.test(at);
  const freeOK = /^\d{1,6}$/.test(minFree);
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (!cache || !timeOK || !freeOK) {
      return;
    }
    const move: Schedule = {
      every,
      ...(every !== "hourly" ? { at } : {}),
      ...(every === "weekly" ? { weekday: weekday as Schedule["weekday"] } : {}),
    };
    preview(send({ pool: cache, move, minFreeGB: Number(minFree) }));
  };
  return (
    <Form className="flex flex-col gap-4" onSubmit={submit}>
      <div className="flex flex-col gap-2">
        <p id={`${id}-pool`} className="font-medium text-sm">
          {intl.formatMessage(m("storage.cache.pool"))}
        </p>
        <RadioGroup
          aria-labelledby={`${id}-pool`}
          value={cache}
          onValueChange={setCache}
          className="flex flex-col gap-2"
        >
          {choices.map((p) => (
            <div key={p.id} className="flex items-start gap-3">
              <RadioGroupItem id={`${id}-${p.id}`} value={p.id} className="mt-0.5" />
              <Label htmlFor={`${id}-${p.id}`} className="flex flex-col items-start gap-0.5">
                <span>{p.spec.name}</span>
                <span className="font-normal text-muted-foreground text-xs">
                  {intl.formatMessage(m("storage.cache.poolLine"), {
                    free: f.bytes(p.status?.freeBytes ?? 0),
                  })}
                </span>
              </Label>
            </div>
          ))}
        </RadioGroup>
      </div>
      <div className="flex flex-col gap-2">
        <p id={`${id}-every`} className="font-medium text-sm">
          {intl.formatMessage(m("storage.cache.moveEvery"))}
        </p>
        <RadioGroup
          aria-labelledby={`${id}-every`}
          value={every}
          onValueChange={(v) => setEvery(v as Schedule["every"])}
          className="flex flex-wrap gap-4"
        >
          {(["hourly", "daily", "weekly"] as const).map((e) => (
            <div key={e} className="flex items-center gap-2">
              <RadioGroupItem id={`${id}-every-${e}`} value={e} />
              <Label htmlFor={`${id}-every-${e}`}>
                {intl.formatMessage(m("storage.schedule.every"), { every: e })}
              </Label>
            </div>
          ))}
        </RadioGroup>
      </div>
      {every !== "hourly" ? (
        <Field
          label={intl.formatMessage(m("storage.cache.at"))}
          error={timeOK ? undefined : intl.formatMessage(m("storage.cache.atInvalid"))}
        >
          <Input type="time" value={at} onChange={(e) => setAt(e.target.value)} className="w-32" />
        </Field>
      ) : null}
      {every === "weekly" ? (
        <div className="flex flex-col gap-2">
          <p id={`${id}-weekday`} className="font-medium text-sm">
            {intl.formatMessage(m("storage.cache.weekday"))}
          </p>
          <RadioGroup
            aria-labelledby={`${id}-weekday`}
            value={weekday}
            onValueChange={setWeekday}
            className="flex flex-wrap gap-3"
          >
            {weekdays.map((d) => (
              <div key={d} className="flex items-center gap-2">
                <RadioGroupItem id={`${id}-day-${d}`} value={d} />
                <Label htmlFor={`${id}-day-${d}`}>
                  {intl.formatMessage(m("storage.schedule.weekday"), { weekday: d })}
                </Label>
              </div>
            ))}
          </RadioGroup>
        </div>
      ) : null}
      <Field
        label={intl.formatMessage(m("storage.cache.minFree"))}
        description={intl.formatMessage(m("storage.cache.minFreeHelp"))}
        error={freeOK ? undefined : intl.formatMessage(m("storage.cache.minFreeInvalid"))}
      >
        <Input
          inputMode="numeric"
          value={minFree}
          onChange={(e) => setMinFree(e.target.value)}
          className="w-32"
        />
      </Field>
      <DialogFooter>
        <Button type="submit" busy={busy} disabled={!cache || !timeOK || !freeOK}>
          {intl.formatMessage(m("storage.action.preview"))}
        </Button>
      </DialogFooter>
    </Form>
  );
}

function CacheScreenBody() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const pools = usePools();
  const change = useStorageChange();
  const parity = pools.items.filter((p) => p.spec.type === "parity");
  const kind = pools.kind;
  const save = (pool: Pool, cache: PoolSpec["cache"] | undefined): Sender => {
    const { cache: _old, ...rest } = pool.spec;
    const spec: PoolSpec = cache ? { ...rest, cache } : rest;
    return (options) =>
      kind
        ? updateResource(api, kind, pool.id, { spec, revision: pool.resource.revision }, options)
        : Promise.reject(new Error("storage.pool"));
  };
  const edit = (pool: Pool) => {
    const choices = cachePools(pools.items, pool.id);
    change.launch({
      title: intl.formatMessage(m("storage.cache.setTitle"), { pool: pool.spec.name }),
      description: intl.formatMessage(
        pool.spec.cache ? m("storage.cache.changeHelp") : m("storage.cache.setHelp"),
      ),
      form: (preview, busy) => (
        <CacheForm
          pool={pool}
          choices={choices}
          busy={busy}
          preview={(s) => preview(s)}
          send={(c) => save(pool, c)}
        />
      ),
    });
  };
  const removeCache = (pool: Pool) =>
    change.launch({
      title: intl.formatMessage(m("storage.cache.removeTitle"), { pool: pool.spec.name }),
      description: intl.formatMessage(m("storage.cache.removeHelp")),
      send: save(pool, undefined),
    });
  const canEdit = allowed("storage.pool.update");
  return (
    <Gate
      pending={pools.pending}
      error={pools.error}
      failed={intl.formatMessage(m("storage.pools.failed"))}
      onRetry={() => void pools.refetch()}
    >
      <div className="mx-auto flex max-w-5xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("storage.cache.title"))}
          description={intl.formatMessage(m("storage.cache.description"))}
        />
        <Alert tone="info" title={intl.formatMessage(m("storage.cache.howTitle"))}>
          {intl.formatMessage(m("storage.cache.how"))}
        </Alert>
        {parity.length === 0 ? (
          <EmptyState
            icon={Zap}
            title={intl.formatMessage(m("storage.cache.empty"))}
            description={intl.formatMessage(m("storage.cache.emptyHelp"))}
            action={
              <Button asChild>
                <Link to={`${base}/pools/new`}>{intl.formatMessage(m("storage.pools.new"))}</Link>
              </Button>
            }
          />
        ) : (
          <div className="flex flex-col gap-4">
            {parity.map((p) => {
              const cache = p.spec.cache;
              const cachePool = cache ? pools.items.find((c) => c.id === cache.pool) : undefined;
              const choices = cachePools(pools.items, p.id);
              return (
                <Card key={p.id}>
                  <CardHeader className="gap-2">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <CardTitle>
                        <Link
                          to={`${base}/pools/${p.id}`}
                          className="hover:underline focus-visible:focus-ring"
                        >
                          {p.spec.name}
                        </Link>
                      </CardTitle>
                      <span className="flex items-center gap-2">
                        <TypeBadge type={p.spec.type} />
                        <HealthDot health={p.status?.health} />
                      </span>
                    </div>
                  </CardHeader>
                  <CardContent className="flex flex-col gap-3">
                    {cache ? (
                      <Facts>
                        <Fact label={intl.formatMessage(m("storage.cache.pool"))}>
                          {cachePool ? (
                            <Link
                              to={`${base}/pools/${cachePool.id}`}
                              className="hover:underline focus-visible:focus-ring"
                            >
                              {cachePool.spec.name}
                            </Link>
                          ) : (
                            cache.pool
                          )}
                        </Fact>
                        <Fact label={intl.formatMessage(m("storage.cache.mover"))}>
                          <ScheduleText schedule={cache.move} />
                        </Fact>
                        <Fact label={intl.formatMessage(m("storage.cache.moverState"))}>
                          <Badge variant={p.status?.mover === "failed" ? "danger" : "outline"}>
                            {intl.formatMessage(m("storage.pool.runState"), {
                              state: p.status?.mover ?? "idle",
                            })}
                          </Badge>
                        </Fact>
                        <Fact label={intl.formatMessage(m("storage.cache.minFree"))}>
                          {intl.formatMessage(m("storage.cache.gb"), {
                            value: cache.minFreeGB ?? 0,
                          })}
                        </Fact>
                      </Facts>
                    ) : (
                      <p className="text-muted-foreground">
                        {intl.formatMessage(m("storage.cache.off"))}
                      </p>
                    )}
                    {p.status?.unread?.length ? (
                      <Alert tone="warning">
                        {intl.formatMessage(m("storage.problem.cache_unreadable"))}
                      </Alert>
                    ) : p.status?.draining?.length ? (
                      <Alert tone="info">{intl.formatMessage(m("storage.cache.draining"))}</Alert>
                    ) : null}
                    {choices.length === 0 && !cache ? (
                      <Alert tone="info">{intl.formatMessage(m("storage.cache.noFastPool"))}</Alert>
                    ) : null}
                    {canEdit && !p.spec.readOnly ? (
                      <div className="flex flex-wrap justify-end gap-2">
                        {cache ? (
                          <Button variant="outline" onClick={() => removeCache(p)}>
                            {intl.formatMessage(m("storage.cache.remove"))}
                          </Button>
                        ) : null}
                        <Button onClick={() => edit(p)} disabled={choices.length === 0}>
                          <Database aria-hidden="true" />
                          {intl.formatMessage(
                            cache ? m("storage.cache.change") : m("storage.cache.set"),
                          )}
                        </Button>
                      </div>
                    ) : null}
                  </CardContent>
                </Card>
              );
            })}
          </div>
        )}
      </div>
      {change.dialog}
    </Gate>
  );
}

export default function CacheScreen() {
  return (
    <StorageScreen>
      <CacheScreenBody />
    </StorageScreen>
  );
}
