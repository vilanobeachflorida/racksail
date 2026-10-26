import { Link } from "@tanstack/react-router";
import { Gauge, Lightbulb } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Alert } from "@/design/components/ui/display";
import { EmptyState } from "@/design/components/ui/states";
import { useFormat } from "@/lib/format";
import type { ResourceContext } from "@/modules/types";
import { isSQL, paths, type SlowQueryDigest, serverOf } from "./api";
import { DatabasesMessages } from "./catalog";
import { CopyButton, formatMs, m } from "./parts";

/** The default slow query time, which a server without one of its own records from. */
const defaultThresholdMs = 1000;

/**
 * A server's slowest kinds of query of the last week, slowest in all
 * first, with the indexes that would let them read fewer rows.
 */
function SlowQueries({ resource }: ResourceContext) {
  const intl = useIntl();
  const format = useFormat();
  const allowed = usePermission();
  const { spec, status } = serverOf(resource);
  if (!isSQL(spec.engine)) {
    return (
      <EmptyState
        icon={Gauge}
        title={intl.formatMessage(m("databases.slow.notSQL"))}
        description={intl.formatMessage(m("databases.slow.notSQLHelp"))}
      />
    );
  }
  const threshold = formatMs(intl, spec.slowQueries?.thresholdMs || defaultThresholdMs);
  const digests = status.slowQueries ?? [];
  const edit = allowed("databases.server.update") ? (
    <Button asChild variant="outline" size="sm">
      <Link to={`${paths.server(resource.id)}/edit`}>
        {intl.formatMessage(m("databases.slow.change"))}
      </Link>
    </Button>
  ) : null;
  if (spec.slowQueries?.disabled) {
    return (
      <Alert tone="info" actions={edit}>
        {intl.formatMessage(m("databases.slow.disabled"))}
      </Alert>
    );
  }
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <p className="text-muted-foreground text-sm">
          {status.slowCheckedAt
            ? intl.formatMessage(m("databases.slow.recorded"), {
                threshold,
                checked: format.relative(new Date(status.slowCheckedAt)),
              })
            : intl.formatMessage(m("databases.slow.notChecked"), { threshold })}
        </p>
        {edit}
      </div>
      {digests.length === 0 ? (
        <EmptyState
          icon={Gauge}
          title={intl.formatMessage(m("databases.slow.none"))}
          description={intl.formatMessage(m("databases.slow.noneHelp"), { threshold })}
        />
      ) : (
        <ol
          className="flex flex-col gap-3"
          aria-label={intl.formatMessage(m("databases.slow.list"))}
        >
          {digests.map((d) => (
            <Digest key={d.id} digest={d} />
          ))}
        </ol>
      )}
    </div>
  );
}

/** One kind of slow query: how it ran, an example of it, and the indexes that would help it. */
function Digest({ digest: d }: { digest: SlowQueryDigest }) {
  const intl = useIntl();
  const format = useFormat();
  const average = d.count > 0 ? d.totalMs / d.count : 0;
  const titleId = `slow-${d.id}`;
  return (
    <li>
      <Card aria-labelledby={titleId}>
        <CardHeader>
          <CardTitle id={titleId} className="font-mono font-normal text-sm">
            <span translate="no" className="break-all">
              {d.fingerprint}
            </span>
          </CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-3">
          <dl className="grid grid-cols-2 gap-x-4 gap-y-1 text-sm sm:grid-cols-4">
            <div>
              <dt className="text-muted-foreground">
                {intl.formatMessage(m("databases.slow.runs"))}
              </dt>
              <dd>{format.number(d.count)}</dd>
            </div>
            <div>
              <dt className="text-muted-foreground">
                {intl.formatMessage(m("databases.slow.average"))}
              </dt>
              <dd>{formatMs(intl, average)}</dd>
            </div>
            <div>
              <dt className="text-muted-foreground">
                {intl.formatMessage(m("databases.slow.slowest"))}
              </dt>
              <dd>{formatMs(intl, d.maxMs)}</dd>
            </div>
            <div>
              <dt className="text-muted-foreground">
                {intl.formatMessage(m("databases.slow.total"))}
              </dt>
              <dd>{formatMs(intl, d.totalMs)}</dd>
            </div>
            {d.database ? (
              <div>
                <dt className="text-muted-foreground">
                  {intl.formatMessage(m("databases.slow.database"))}
                </dt>
                <dd translate="no">{d.database}</dd>
              </div>
            ) : null}
            {d.user ? (
              <div>
                <dt className="text-muted-foreground">
                  {intl.formatMessage(m("databases.slow.user"))}
                </dt>
                <dd translate="no">{d.user}</dd>
              </div>
            ) : null}
            {d.rowsRead ? (
              <div>
                <dt className="text-muted-foreground">
                  {intl.formatMessage(m("databases.slow.rowsRead"))}
                </dt>
                <dd>{format.compact(d.rowsRead)}</dd>
              </div>
            ) : null}
            <div>
              <dt className="text-muted-foreground">
                {intl.formatMessage(m("databases.slow.lastSeen"))}
              </dt>
              <dd>{format.relative(new Date(d.lastSeen))}</dd>
            </div>
          </dl>
          {d.example && d.example !== d.fingerprint ? (
            <div className="flex flex-col gap-1">
              <p className="text-muted-foreground text-xs">
                {intl.formatMessage(m("databases.slow.example"))}
              </p>
              <pre className="overflow-x-auto rounded-md bg-surface-sunken p-3 font-mono text-xs">
                <code translate="no">{d.example}</code>
              </pre>
            </div>
          ) : null}
          {d.suggestions?.length ? (
            <div className="flex flex-col gap-2">
              <p className="flex items-center gap-2 font-medium text-sm">
                <Lightbulb className="size-4 text-warning" aria-hidden="true" />
                {intl.formatMessage(m("databases.slow.suggested"), {
                  count: d.suggestions.length,
                })}
              </p>
              <ul className="flex flex-col gap-2">
                {d.suggestions.map((s) => (
                  <li
                    key={s}
                    className="flex items-start justify-between gap-2 rounded-md bg-surface-sunken p-2"
                  >
                    <code translate="no" className="break-all font-mono text-xs">
                      {s}
                    </code>
                    <CopyButton text={s} label={intl.formatMessage(m("databases.slow.copy"))} />
                  </li>
                ))}
              </ul>
              <p className="text-muted-foreground text-xs">
                {intl.formatMessage(m("databases.slow.suggestedHelp"))}
              </p>
            </div>
          ) : null}
        </CardContent>
      </Card>
    </li>
  );
}

export default function SlowQueriesTab(props: ResourceContext) {
  return (
    <DatabasesMessages>
      <SlowQueries {...props} />
    </DatabasesMessages>
  );
}
