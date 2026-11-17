import { Link } from "@tanstack/react-router";
import { ShieldCheck } from "lucide-react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import type { ResourceContext } from "../types";
import { base, useAccountFindings } from "./api";
import { SecurityMessages } from "./catalog";
import { m } from "./ids";

/** What scans found in an account's files, or in a site's, on its own screen. */
function Tab({ kind, resource }: ResourceContext) {
  const intl = useIntl();
  const account = kind === "core.account" ? resource.id : resource.scope.id;
  const findings = useAccountFindings(account);
  const site =
    kind === "web.site" ? (resource.spec as { name?: string } | undefined)?.name : undefined;
  if (findings.isPending) {
    return <Skeleton className="h-32 w-full" />;
  }
  if (findings.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("security.loadFailed"))}
        error={findings.error}
        onRetry={() => void findings.refetch()}
      />
    );
  }
  const items = (findings.data.items ?? []).filter(
    (f) => f.state !== "resolved" && (!site || f.path.startsWith(`sites/${site}/`)),
  );
  if (items.length === 0) {
    return (
      <EmptyState
        icon={ShieldCheck}
        title={intl.formatMessage(m("security.tab.empty"))}
        description={intl.formatMessage(m("security.tab.emptyHelp"))}
      />
    );
  }
  return (
    <div className="flex flex-col gap-3">
      <ul className="flex flex-col divide-y divide-border rounded-lg border border-border">
        {items.map((f) => (
          <li
            key={f.id}
            className="flex flex-wrap items-center justify-between gap-2 px-4 py-3 text-sm"
          >
            <span className="min-w-0 break-all font-mono text-xs">
              {f.entry
                ? intl.formatMessage(m("security.findings.inArchive"), {
                    entry: f.entry,
                    archive: f.path,
                  })
                : f.path}
            </span>
            <span className="flex items-center gap-2">
              <span>{f.title}</span>
              <Badge variant={f.state === "open" ? "danger" : "neutral"}>
                {intl.formatMessage(m("security.findings.stateName"), { state: f.state })}
              </Badge>
            </span>
          </li>
        ))}
      </ul>
      <div>
        <Button asChild variant="outline">
          <Link to={`${base}/findings`}>{intl.formatMessage(m("security.tab.open"))}</Link>
        </Button>
      </div>
    </div>
  );
}

export default function SecurityTab(props: ResourceContext) {
  return (
    <SecurityMessages>
      <Tab {...props} />
    </SecurityMessages>
  );
}
