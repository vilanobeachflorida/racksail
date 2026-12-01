import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { StatusDot } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { codedText } from "@/lib/coded";
import { useFormat } from "@/lib/format";
import type { ResourceContext } from "@/modules/types";
import { type NameSpec, type NameStatus, partsOf, useDNSProviders, usePublicAddress } from "./api";
import { HomeMessages } from "./catalog";
import { CopyButton, m } from "./parts";

/**
 * Where a dynamic DNS name points and how it is kept: the addresses last
 * seen, the zone or provider that holds it, the records to make by hand
 * while nothing here can, and the address the internet sees now.
 */
function Address({ resource }: ResourceContext) {
  const intl = useIntl();
  const format = useFormat();
  const allowed = usePermission();
  const { spec, status } = partsOf<NameSpec, NameStatus>(resource);
  const now = usePublicAddress();
  const providers = useDNSProviders();
  const provider =
    spec.provider && spec.provider !== "racksail"
      ? (providers.data?.find((p) => p.name === spec.provider)?.title ?? spec.provider)
      : undefined;
  const manual = status.manual ?? [];
  return (
    <div className="flex flex-col gap-4">
      {status.carrierNat ? (
        <Alert tone="warning" title={intl.formatMessage(m("home.address.cgnat"))}>
          {intl.formatMessage(m("home.address.cgnatHelp"))}
        </Alert>
      ) : null}
      <Card aria-labelledby="home-name-points">
        <CardHeader>
          <CardTitle id="home-name-points">
            {intl.formatMessage(m("home.address.points"))}
          </CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-2 text-sm">
          <StatusDot
            status={
              status.phase === "ready" ? "ok" : status.phase === "pending" ? "pending" : "warning"
            }
            label={
              status.phase === "ready"
                ? intl.formatMessage(m("home.address.current"), {
                    where: provider ?? status.zone ?? "",
                  })
                : status.message
                  ? codedText(intl, status)
                  : intl.formatMessage(m("home.overview.checking"))
            }
          />
          <dl className="grid gap-x-6 gap-y-1 sm:grid-cols-[max-content_1fr]">
            <dt className="text-muted-foreground">{intl.formatMessage(m("home.address.ipv4"))}</dt>
            <dd className="font-mono">{status.ipv4 || format.none}</dd>
            {spec.addresses !== "ipv4" ? (
              <>
                <dt className="text-muted-foreground">
                  {intl.formatMessage(m("home.address.ipv6"))}
                </dt>
                <dd className="font-mono">{status.ipv6 || format.none}</dd>
              </>
            ) : null}
            {status.checkedAt ? (
              <>
                <dt className="text-muted-foreground">
                  {intl.formatMessage(m("home.address.checked"))}
                </dt>
                <dd>{format.relative(new Date(status.checkedAt))}</dd>
              </>
            ) : null}
            {status.changedAt ? (
              <>
                <dt className="text-muted-foreground">
                  {intl.formatMessage(m("home.address.changed"))}
                </dt>
                <dd>{format.dateTime(new Date(status.changedAt))}</dd>
              </>
            ) : null}
          </dl>
        </CardContent>
      </Card>
      {manual.length > 0 ? (
        <Card aria-labelledby="home-name-manual">
          <CardHeader>
            <CardTitle id="home-name-manual">
              {intl.formatMessage(m("home.address.manual"))}
            </CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-2">
            <p className="text-sm">{intl.formatMessage(m("home.address.manualHelp"))}</p>
            <Table aria-label={intl.formatMessage(m("home.address.manual"))}>
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m("home.address.recordName"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("home.address.recordType"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("home.address.recordValue"))}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {manual.map((r) => (
                  <TableRow key={`${r.type}/${r.value}`}>
                    <TableCell className="font-mono" translate="no">
                      {r.name}
                    </TableCell>
                    <TableCell translate="no">{r.type}</TableCell>
                    <TableCell className="font-mono">
                      <span className="inline-flex items-center gap-1">
                        <span translate="no">{r.value}</span>
                        <CopyButton
                          text={r.value}
                          label={intl.formatMessage(m("home.once.copy"))}
                        />
                      </span>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      ) : null}
      {allowed("home.dynamic_dns.read") ? (
        <Card aria-labelledby="home-name-now">
          <CardHeader>
            <CardTitle id="home-name-now">{intl.formatMessage(m("home.address.now"))}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-1 text-sm">
            {now.isPending ? <Skeleton className="h-8 w-full" /> : null}
            {now.data
              ? (["ipv4", "ipv6"] as const).map((family) => {
                  const a = now.data[family];
                  return (
                    <p key={family}>
                      {intl.formatMessage(m("home.address.seen"), {
                        family,
                        nat: String(Boolean(a.carrierNat)),
                        address: a.address ? (
                          <span className="font-mono">{a.address}</span>
                        ) : (
                          <span className="text-muted-foreground">
                            {a.error
                              ? codedText(intl, {
                                  code: a.code,
                                  message: a.error,
                                  params: a.params,
                                })
                              : intl.formatMessage(m("home.address.none"))}
                          </span>
                        ),
                      })}
                    </p>
                  );
                })
              : null}
          </CardContent>
        </Card>
      ) : null}
    </div>
  );
}

export default function AddressTab(props: ResourceContext) {
  return (
    <HomeMessages>
      <Address {...props} />
    </HomeMessages>
  );
}
