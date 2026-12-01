import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { asMigration, useMigrationKind } from "../api";
import { MigrationMessages } from "../i18n";
import { m } from "../m";

function Summary() {
  const intl = useIntl();
  const { kind } = useMigrationKind();
  const migrations = useResourceList(kind);
  if (migrations.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("migration.card.failed"))}
        error={migrations.error}
        onRetry={() => void migrations.refetch()}
      />
    );
  }
  if (!migrations.data) {
    return <Skeleton className="h-12 w-full" />;
  }
  const active = (migrations.data?.items ?? [])
    .map(asMigration)
    .filter(
      (mig) => mig.status?.stage !== "finished" && mig.status?.stage !== "rolled_back",
    ).length;
  return (
    <div className="flex flex-col gap-3">
      <p className={active > 0 ? "font-medium" : "text-muted-foreground"}>
        {active > 0
          ? intl.formatMessage(m("migration.card.active"), { count: active })
          : intl.formatMessage(m("migration.card.empty"))}
      </p>
      <Button asChild variant="outline" size="sm" className="self-start">
        <Link to="/migration">{intl.formatMessage(m("migration.card.open"))}</Link>
      </Button>
    </div>
  );
}

/** The home screen shows a module's card as it is, so the card has its own frame and title. */
export default function MigrationsCard() {
  const intl = useIntl();
  return (
    <Card aria-labelledby="migration-card" className="h-full">
      <CardHeader>
        <CardTitle id="migration-card">{intl.formatMessage(m("migration.card.title"))}</CardTitle>
      </CardHeader>
      <CardContent>
        <MigrationMessages fallback={<Skeleton className="h-12 w-full" />}>
          <Summary />
        </MigrationMessages>
      </CardContent>
    </Card>
  );
}
