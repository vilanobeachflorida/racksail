import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import type { ResourceContext } from "../types";
import { type AddressSpec, type AddressStatus, kinds } from "./api";
import { withNetworkMessages } from "./i18n";
import { LoadFailed } from "./layout";
import { Mono, RoleBadge } from "./parts";
import { useTypedList } from "./resources";
import { m } from "./text";

/** An account's IP addresses tab: those dedicated to it, and whether its traffic leaves from them. */
function AccountAddresses({ resource }: ResourceContext) {
  const intl = useIntl();
  const addresses = useTypedList<AddressSpec, AddressStatus>(kinds.address, {
    owner: resource.id,
  });
  if (addresses.error) {
    return <LoadFailed error={addresses.error} onRetry={() => void addresses.refetch()} />;
  }
  if (!addresses.items) {
    return <Skeleton className="h-24 w-full" />;
  }
  const manage = (
    <Link
      to="/network/addresses"
      className="text-primary text-sm underline-offset-4 hover:underline focus-visible:focus-ring"
    >
      {intl.formatMessage(m("network.account.manage"))}
    </Link>
  );
  if (addresses.items.length === 0) {
    return (
      <EmptyState
        title={intl.formatMessage(m("network.account.none"))}
        description={intl.formatMessage(m("network.account.none_description"))}
        action={manage}
      />
    );
  }
  return (
    <div className="flex flex-col gap-3">
      <Table aria-label={intl.formatMessage(m("network.account.title"))}>
        <TableHeader>
          <TableRow>
            <TableHead>{intl.formatMessage(m("network.addresses.address"))}</TableHead>
            <TableHead>{intl.formatMessage(m("network.addresses.role"))}</TableHead>
            <TableHead>{intl.formatMessage(m("network.account.traffic"))}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {addresses.items.map((a) => (
            <TableRow key={a.id}>
              <TableCell>
                <Mono className="text-sm">{a.spec.address}</Mono>
              </TableCell>
              <TableCell>
                <RoleBadge role={a.spec.role} />
              </TableCell>
              <TableCell>
                {a.spec.outbound ? (
                  <Badge variant="info">
                    {intl.formatMessage(m("network.addresses.outbound"))}
                  </Badge>
                ) : (
                  <span className="text-muted-foreground">
                    {intl.formatMessage(m("network.account.shared_out"))}
                  </span>
                )}
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      {manage}
    </div>
  );
}

export default withNetworkMessages(AccountAddresses);
