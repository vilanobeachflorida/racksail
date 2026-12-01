import { useIntl } from "react-intl";
import { useResourceList } from "@/app/screens/resources/queries";
import { Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { joinDetails } from "@/design/words";
import type { Schemas } from "@/lib/api/client";
import { runtimeKind, useRuntimeLines, useWebKind } from "../api";
import { m } from "../messages";
import { Section, withScreenMessages } from "../parts";

type Runtime = Schemas["WebRuntime"];

/**
 * The runtimes on the server: what sites use, installed the first time a
 * site needs them and removed when the last one goes, and every line sites
 * can choose with when it stops getting fixes.
 */
function Runtimes() {
  const intl = useIntl();
  const kind = useWebKind(runtimeKind);
  const installed = useResourceList(kind);
  const lines = useRuntimeLines();
  const runtimes = ((installed.data?.items ?? []) as unknown as Runtime[]).filter(
    (r) => !r.deletedAt,
  );
  return (
    <div className="flex flex-col gap-8">
      <Section
        title={intl.formatMessage(m("web.runtimes.installed"))}
        description={intl.formatMessage(m("web.runtimes.installedHelp"))}
      >
        {installed.isError ? (
          <ErrorState
            title={intl.formatMessage(m("web.runtimes.installedFailed"))}
            error={installed.error}
            onRetry={() => void installed.refetch()}
          />
        ) : installed.isPending ? (
          <Skeleton className="h-24 w-full" />
        ) : runtimes.length === 0 ? (
          <EmptyState
            title={intl.formatMessage(m("web.runtimes.none"))}
            description={intl.formatMessage(m("web.runtimes.noneHelp"))}
          />
        ) : (
          <ul className="flex flex-col divide-y divide-border rounded-lg border border-border">
            {runtimes
              .sort((a, b) =>
                `${a.spec.name}${a.spec.version}`.localeCompare(`${b.spec.name}${b.spec.version}`),
              )
              .map((r) => (
                <li key={r.id} className="flex flex-wrap items-center gap-3 p-3">
                  <span className="flex-1 text-sm">
                    {intl.formatMessage(m("web.runtimes.line"), {
                      runtime: r.spec.name,
                      version: r.spec.version,
                    })}
                  </span>
                  {r.status?.patch ? (
                    <span className="font-mono text-muted-foreground text-xs">
                      {r.status.patch}
                    </span>
                  ) : null}
                  {r.status?.latest && r.status.latest !== r.status.patch ? (
                    <span className="text-muted-foreground text-xs">
                      {intl.formatMessage(m("web.runtimes.moving"), { patch: r.status.latest })}
                    </span>
                  ) : null}
                  {r.status?.legacy ? (
                    <Badge variant="warning">{intl.formatMessage(m("web.runtimes.legacy"))}</Badge>
                  ) : null}
                  <Badge
                    variant={
                      r.status?.phase === "ready"
                        ? "success"
                        : r.status?.phase === "failed"
                          ? "danger"
                          : "neutral"
                    }
                  >
                    {intl.formatMessage(m("web.state.phase"), {
                      phase: r.status?.phase ?? "pending",
                    })}
                  </Badge>
                </li>
              ))}
          </ul>
        )}
      </Section>
      <Section
        title={intl.formatMessage(m("web.runtimes.lines"))}
        description={intl.formatMessage(m("web.runtimes.linesHelp"))}
      >
        {lines.isError ? (
          <ErrorState
            title={intl.formatMessage(m("web.runtimes.linesFailed"))}
            error={lines.error}
            onRetry={() => void lines.refetch()}
          />
        ) : lines.isPending ? (
          <Skeleton className="h-48 w-full" />
        ) : (
          <div className="grid gap-4 sm:grid-cols-2">
            {(lines.data?.runtimes ?? [])
              .filter((r) => !r.tool)
              .map((r) => (
                <div
                  key={r.name}
                  className="flex flex-col gap-2 rounded-lg border border-border p-4"
                >
                  <span className="font-medium">{r.title}</span>
                  <ul className="flex flex-col gap-1 text-sm">
                    {(r.lines ?? []).map((l) => (
                      <li key={l.version} className="flex items-center justify-between gap-2">
                        <span>
                          {joinDetails(intl, [
                            l.version,
                            l.default && intl.formatMessage(m("web.runtimes.recommended")),
                          ])}
                        </span>
                        <span className="text-muted-foreground text-xs">
                          {l.eol ? intl.formatMessage(m("web.runtimes.eol"), { eol: l.eol }) : ""}
                        </span>
                      </li>
                    ))}
                  </ul>
                </div>
              ))}
          </div>
        )}
      </Section>
    </div>
  );
}

export default withScreenMessages(Runtimes);
