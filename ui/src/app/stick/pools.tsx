import { Link } from "@tanstack/react-router";
import { Database, Download, Plus } from "lucide-react";
import { useId } from "react";
import { type MessageDescriptor, useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { codedText } from "@/lib/coded";
import { useFormat } from "@/lib/format";
import { cn } from "@/lib/utils";
import { usePermission } from "../modules";
import { ChangeDialog, useChangeFlow } from "../settings/change-flow";
import type { PoolChoice, useStickPools } from "./api";
import { m } from "./messages";

type Needed = "storage" | "backups";

/** Offers to turn on the module something here needs, and says what for. */
export function TurnOn({
  module,
  why,
  label,
}: {
  module: Needed;
  why: MessageDescriptor;
  label: MessageDescriptor;
}) {
  const intl = useIntl();
  return (
    <div className="flex flex-col items-start gap-2">
      <p className="text-muted-foreground text-sm">{intl.formatMessage(why)}</p>
      <TurnOnButton module={module} label={label} />
    </div>
  );
}

/** Previews turning a module on. */
export function TurnOnButton({
  module,
  label,
  size,
}: {
  module: Needed;
  label: MessageDescriptor;
  size?: "sm";
}) {
  const intl = useIntl();
  const api = useApi();
  const flow = useChangeFlow();
  return (
    <>
      <Button
        {...(size ? { size } : {})}
        aria-haspopup="dialog"
        busy={flow.busy}
        onClick={() =>
          void flow.preview((dryRun) =>
            unwrap(
              api.POST("/api/v1/modules/{id}/actions/turn_on", {
                params: { path: { id: module }, query: { dryRun } },
              }),
            ),
          )
        }
      >
        {intl.formatMessage(label)}
      </Button>
      <ChangeDialog flow={flow} />
    </>
  );
}

/** The ways to a pool that isn't there yet: a new one, or one the disks have already. */
function OtherPools() {
  const intl = useIntl();
  const allowed = usePermission();
  if (!allowed("storage.pool.create")) {
    return null;
  }
  return (
    <div className="flex flex-wrap gap-2">
      <Button asChild size="sm" variant="outline">
        <Link to="/storage/pools/new">
          <Plus aria-hidden="true" />
          {intl.formatMessage(m("stick.poolNew"))}
        </Link>
      </Button>
      <Button asChild size="sm" variant="outline">
        <Link to="/storage/import">
          <Download aria-hidden="true" />
          {intl.formatMessage(m("stick.poolImport"))}
        </Link>
      </Button>
    </div>
  );
}

/** Whether the server whose data is on a pool can come back from it. */
const comesBack = (pool: PoolChoice) => !pool.server?.damaged && !pool.server?.newer;

/**
 * What a pool is good for here: a place for this server's data, also when
 * another's has to be set aside first, or one that a server comes back from.
 */
function can(pool: PoolChoice, use: "place" | "back"): boolean {
  return use === "back" ? comesBack(pool) : pool.usable || pool.server !== undefined;
}

function Pool({ id, pool, use }: { id: string; pool: PoolChoice; use: "place" | "back" }) {
  const intl = useIntl();
  const f = useFormat();
  const possible = can(pool, use);
  const server = pool.server;
  return (
    <label
      htmlFor={id}
      className={cn(
        "flex gap-3 rounded-lg border p-3 has-[[data-state=checked]]:border-primary",
        possible && "cursor-pointer",
      )}
    >
      <RadioGroupItem id={id} value={pool.id} disabled={!possible} className="mt-1" />
      <span className="flex min-w-0 flex-col gap-1">
        <span className="flex flex-wrap items-center gap-2">
          <span className="font-medium" translate="no">
            {pool.name}
          </span>
          {pool.rotational ? (
            <Badge variant="outline">{intl.formatMessage(m("stick.poolHardDisks"))}</Badge>
          ) : null}
          {pool.readOnly ? (
            <Badge variant="outline">{intl.formatMessage(m("stick.poolReadOnly"))}</Badge>
          ) : null}
        </span>
        <span className="text-muted-foreground text-sm">
          {intl.formatMessage(m("stick.poolSize"), {
            free: f.bytes(pool.freeBytes),
            size: f.bytes(pool.sizeBytes),
          })}
        </span>
        {server ? (
          <span className="text-sm">
            {server.lastUsed
              ? intl.formatMessage(m("stick.poolServerUsed"), {
                  name: server.name,
                  when: f.date(new Date(server.lastUsed)),
                })
              : intl.formatMessage(m("stick.poolServer"), { name: server.name })}
          </span>
        ) : null}
        {possible ? null : (
          <span className="text-sm">
            {use === "back"
              ? server?.damaged
                ? intl.formatMessage(m("stick.poolServerDamaged"))
                : intl.formatMessage(m("stick.poolServerNewer"), {
                    version: server?.racksail ?? "",
                  })
              : codedText(intl, pool.problem ?? {})}
          </span>
        )}
      </span>
    </label>
  );
}

/**
 * The server's pools, one to choose: a place for the server's own data, or
 * the one that has the data of the server to bring back. Without one that
 * will do, it says what to do first.
 */
export function PoolPicker({
  pools,
  use,
  chosen,
  onChoose,
}: {
  pools: ReturnType<typeof useStickPools>;
  use: "place" | "back";
  chosen: string;
  onChoose: (id: string) => void;
}) {
  const intl = useIntl();
  const id = useId();
  if (!pools.data) {
    return pools.isError ? (
      <ErrorState
        title={intl.formatMessage(m("stick.poolsFailed"))}
        error={pools.error}
        onRetry={() => void pools.refetch()}
      />
    ) : (
      <Skeleton className="h-32 w-full" />
    );
  }
  const shown = pools.data.filter((p) => (use === "back" ? p.server !== undefined : !p.current));
  const back = use === "back";
  if (shown.length === 0) {
    return (
      <EmptyState
        icon={Database}
        title={intl.formatMessage(m(back ? "stick.poolsNoServer" : "stick.poolsNone"))}
        description={intl.formatMessage(
          m(back ? "stick.poolsNoServerHelp" : "stick.poolsNoneHelp"),
        )}
        action={<OtherPools />}
      />
    );
  }
  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-col gap-1">
        <h3 id={`${id}-label`} className="font-medium">
          {intl.formatMessage(m(back ? "stick.poolsBack" : "stick.pools"))}
        </h3>
        {back ? null : (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("stick.poolsHelp"))}
          </p>
        )}
      </div>
      <RadioGroup
        value={chosen}
        onValueChange={onChoose}
        aria-labelledby={`${id}-label`}
        className="gap-3"
      >
        {shown.map((p) => (
          <Pool key={p.id} id={`${id}-${p.id}`} pool={p} use={use} />
        ))}
      </RadioGroup>
      <OtherPools />
    </div>
  );
}
