import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { base, useSecuritySummary, useSecurityUpdates } from "./api";
import { SecurityMessages } from "./catalog";
import { m } from "./ids";

/** What scans found that nobody dealt with yet, for the home screen. */
function Summary() {
  const intl = useIntl();
  useSecurityUpdates();
  const summary = useSecuritySummary();
  if (summary.isPending) {
    return <Skeleton className="h-16 w-full" />;
  }
  if (summary.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("security.card.failed"))}
        error={summary.error}
        onRetry={() => void summary.refetch()}
      />
    );
  }
  const count = summary.data.open;
  return (
    <div className="flex flex-col gap-2 text-sm">
      <p>{intl.formatMessage(m("security.card.open"), { count })}</p>
      <Link
        to={count > 0 ? `${base}/findings` : base}
        className="text-primary hover:underline focus-visible:focus-ring"
      >
        {intl.formatMessage(m("security.card.link"))}
      </Link>
    </div>
  );
}

/** The home screen shows a module's card as it is, so the card has its own frame and title. */
export default function SecurityCard() {
  const intl = useIntl();
  return (
    <Card aria-labelledby="security-card" className="h-full">
      <CardHeader>
        <CardTitle id="security-card">{intl.formatMessage(m("security.name"))}</CardTitle>
      </CardHeader>
      <CardContent>
        <SecurityMessages optional fallback={<Skeleton className="h-16 w-full" />}>
          <Summary />
        </SecurityMessages>
      </CardContent>
    </Card>
  );
}
