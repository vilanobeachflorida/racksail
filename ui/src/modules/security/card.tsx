import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { Skeleton } from "@/design/components/ui/skeleton";
import { base, useFindingCount } from "./api";
import { SecurityMessages } from "./catalog";
import { m } from "./ids";

/** What scans found that nobody dealt with yet, for the home screen. */
function Card() {
  const intl = useIntl();
  const open = useFindingCount("open");
  if (open.isPending) {
    return <Skeleton className="h-16 w-full" />;
  }
  if (open.isError) {
    return (
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(m("security.card.failed"))}
      </p>
    );
  }
  const { count, more } = open.data;
  return (
    <div className="flex flex-col gap-2 text-sm">
      <p>
        {intl.formatMessage(m(more ? "security.card.openMore" : "security.card.open"), { count })}
      </p>
      <Link
        to={count > 0 ? `${base}/findings` : base}
        className="text-primary hover:underline focus-visible:focus-ring"
      >
        {intl.formatMessage(m("security.card.link"))}
      </Link>
    </div>
  );
}

export default function SecurityCard() {
  return (
    <SecurityMessages optional fallback={<Skeleton className="h-16 w-full" />}>
      <Card />
    </SecurityMessages>
  );
}
