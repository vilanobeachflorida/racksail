import { Link } from "@tanstack/react-router";
import { PackageCheck } from "lucide-react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import type { ResourceContext } from "../../types";
import { paths, useInstallations } from "../api";
import { withMarketplaceMessages } from "../catalog";
import { m } from "../messages";
import { InstallationRow } from "../screens/installed";

/** What is installed from catalogs into an account, on the account's own screen. */
function AccountApps({ resource }: ResourceContext) {
  const intl = useIntl();
  const list = useInstallations({ account: resource.id });
  if (list.isPending) {
    return <Skeleton className="h-32 w-full" />;
  }
  if (list.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("marketplace.installed.failed"))}
        error={list.error}
        onRetry={() => void list.refetch()}
      />
    );
  }
  const all = list.data ?? [];
  if (all.length === 0) {
    return (
      <EmptyState
        icon={PackageCheck}
        title={intl.formatMessage(m("marketplace.tab.empty"))}
        description={intl.formatMessage(m("marketplace.tab.emptyHelp"))}
        action={
          <Button asChild variant="outline">
            <Link to={paths.browse}>{intl.formatMessage(m("marketplace.installed.browse"))}</Link>
          </Button>
        }
      />
    );
  }
  return (
    <ul className="rounded-lg border border-border bg-card px-4">
      {all.map((inst) => (
        <InstallationRow key={inst.id} inst={inst} accounts={new Map()} showPlace={false} />
      ))}
    </ul>
  );
}

export default withMarketplaceMessages(AccountApps);
