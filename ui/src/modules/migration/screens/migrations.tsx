import { Link } from "@tanstack/react-router";
import { Plus, Truck } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { ScreenSkeleton } from "@/app/screens/catalog";
import type { Kind } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { asMigration, list, migrationPath, whereFrom } from "../api";
import { m } from "../m";
import { MigrationScreen, StageBadge, useWork } from "../shared";

function Migrations({ kind }: { kind: Kind }) {
  const intl = useIntl();
  const may = usePermission();
  const migrations = useResourceList(kind);
  const work = useWork();
  const create = may("migration.migration.create") ? (
    <Button asChild>
      <Link to="/migration/new">
        <Plus aria-hidden="true" />
        {intl.formatMessage(m("migration.list.new"))}
      </Link>
    </Button>
  ) : null;
  if (migrations.isPending) {
    return <ScreenSkeleton />;
  }
  if (migrations.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("migration.list.loadFailed"))}
        error={migrations.error}
        headingLevel={1}
        onRetry={() => void migrations.refetch()}
      />
    );
  }
  const items = migrations.data.items.map(asMigration);
  return (
    <div className="mx-auto flex max-w-6xl flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex min-w-0 flex-col gap-1">
          <h1 className="font-semibold text-2xl">
            {intl.formatMessage(m("migration.list.title"))}
          </h1>
          <p className="max-w-prose text-muted-foreground">
            {intl.formatMessage(m("migration.list.description"))}
          </p>
        </div>
        {items.length > 0 ? create : null}
      </header>
      {items.length === 0 ? (
        <EmptyState
          icon={Truck}
          title={intl.formatMessage(m("migration.list.empty.title"))}
          description={intl.formatMessage(m("migration.list.empty.description"))}
          action={create}
        />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("migration.list.column.name"))}</TableHead>
              <TableHead>{intl.formatMessage(m("migration.list.column.source"))}</TableHead>
              <TableHead>{intl.formatMessage(m("migration.list.column.stage"))}</TableHead>
              <TableHead>{intl.formatMessage(m("migration.list.column.accounts"))}</TableHead>
              <TableHead>{intl.formatMessage(m("migration.list.column.state"))}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {items.map((mig) => {
              const accounts = list(mig.status?.plan?.accounts).filter((a) => !a.skip).length;
              const now = work(mig);
              return (
                <TableRow key={mig.id}>
                  <TableCell>
                    <Link
                      to={migrationPath(mig.id)}
                      className="font-medium underline-offset-4 hover:underline"
                    >
                      {mig.spec.name}
                    </Link>
                  </TableCell>
                  <TableCell>{whereFrom(mig.spec)}</TableCell>
                  <TableCell>
                    <StageBadge stage={mig.status?.stage} />
                  </TableCell>
                  <TableCell>{intl.formatNumber(accounts)}</TableCell>
                  <TableCell className="text-muted-foreground">
                    {now ??
                      (mig.status?.failed
                        ? intl.formatMessage(m("migration.list.failed"))
                        : intl.formatMessage(m("migration.list.idle")))}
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

export default function MigrationsScreen() {
  return <MigrationScreen>{(kind) => <Migrations kind={kind} />}</MigrationScreen>;
}
