import { useMutation } from "@tanstack/react-query";
import { Check, CircleAlert, Radar } from "lucide-react";
import { useIntl } from "react-intl";
import { When } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Alert, Badge } from "@/design/components/ui/display";
import { ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useApi } from "@/lib/api/context";
import { checkDelegation, type DelegationReport, type Zone } from "../api";
import { m } from "../i18n";
import { isReverseZone } from "../model";
import { CopyButton, DnsName } from "../parts";

/** Whether what was found matches what was expected, in words and with an icon. */
function Match({ match, label }: { match: boolean; label?: string }) {
  const intl = useIntl();
  return (
    <Badge variant={match ? "success" : "danger"}>
      {match ? <Check aria-hidden="true" /> : <CircleAlert aria-hidden="true" />}
      {label ?? intl.formatMessage(m("dns.delegation.match"), { match: match ? "yes" : "no" })}
    </Badge>
  );
}

/** Names or values as a list, or a dash when there are none. */
function Values({ values }: { values: readonly string[] | null | undefined }) {
  const intl = useIntl();
  if (!values || values.length === 0) {
    return (
      <span className="text-muted-foreground text-xs">
        {intl.formatMessage(m("dns.delegation.nothing"))}
      </span>
    );
  }
  return (
    <ul className="flex flex-col">
      {values.map((v) => (
        <li key={v} className="wrap-anywhere font-mono text-xs" translate="no">
          <DnsName name={v} />
        </li>
      ))}
    </ul>
  );
}

/** What the parent zone and the name servers answered about the zone. */
function Report({ report }: { report: DelegationReport }) {
  const intl = useIntl();
  return (
    <div className="flex flex-col gap-4">
      {report.error ? <Alert tone="warning">{report.error}</Alert> : null}
      <Alert
        tone={report.delegated && report.match ? "success" : "warning"}
        title={intl.formatMessage(m("dns.delegation.summary"), {
          state: !report.delegated ? "none" : report.match ? "match" : "differs",
          parent: report.parent,
        })}
      >
        {intl.formatMessage(m("dns.delegation.checkedAt"), {
          when: <When key="when" time={report.checkedAt} />,
        })}
      </Alert>
      <Table>
        <TableCaption className="sr-only">
          {intl.formatMessage(m("dns.delegation.compare"))}
        </TableCaption>
        <TableHeader>
          <TableRow className="hover:bg-transparent">
            <TableHead scope="col">{intl.formatMessage(m("dns.delegation.what"))}</TableHead>
            <TableHead scope="col">{intl.formatMessage(m("dns.delegation.expected"))}</TableHead>
            <TableHead scope="col">{intl.formatMessage(m("dns.delegation.found"))}</TableHead>
            <TableHead scope="col">{intl.formatMessage(m("dns.delegation.result"))}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          <TableRow>
            <TableCell className="font-medium">
              {intl.formatMessage(m("dns.delegation.nsRow"))}
            </TableCell>
            <TableCell>
              <Values values={report.expected} />
            </TableCell>
            <TableCell>
              <Values values={report.nameservers} />
            </TableCell>
            <TableCell>
              <Match match={report.delegated && report.match} />
            </TableCell>
          </TableRow>
          {(report.glue ?? []).map((g) => (
            <TableRow key={g.name}>
              <TableCell className="font-medium">
                {intl.formatMessage(m("dns.delegation.glueRow"), { name: g.name })}
              </TableCell>
              <TableCell>
                <Values values={g.expected} />
              </TableCell>
              <TableCell>
                <Values values={g.found} />
              </TableCell>
              <TableCell>
                <Match match={g.match} />
              </TableCell>
            </TableRow>
          ))}
          {report.ds.signed || (report.ds.found ?? []).length > 0 ? (
            <TableRow>
              <TableCell className="font-medium">
                {intl.formatMessage(m("dns.delegation.dsRow"))}
              </TableCell>
              <TableCell>
                <Values values={report.ds.expected} />
              </TableCell>
              <TableCell>
                <Values values={report.ds.found} />
              </TableCell>
              <TableCell>
                <Match match={report.ds.match} />
              </TableCell>
            </TableRow>
          ) : null}
        </TableBody>
      </Table>
      {(report.servers ?? []).length > 0 ? (
        <Table>
          <TableCaption className="sr-only">
            {intl.formatMessage(m("dns.delegation.servers"))}
          </TableCaption>
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead scope="col">{intl.formatMessage(m("dns.delegation.server"))}</TableHead>
              <TableHead scope="col">{intl.formatMessage(m("dns.delegation.address"))}</TableHead>
              <TableHead scope="col">{intl.formatMessage(m("dns.delegation.answers"))}</TableHead>
              <TableHead scope="col">{intl.formatMessage(m("dns.delegation.serial"))}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {(report.servers ?? []).map((s) => (
              <TableRow key={`${s.name}:${s.address}`}>
                <TableCell className="font-mono text-xs" translate="no">
                  {s.name}
                </TableCell>
                <TableCell className="font-mono text-xs" translate="no">
                  {s.address}
                </TableCell>
                <TableCell>
                  <Match
                    match={s.answers}
                    label={intl.formatMessage(m("dns.delegation.answer"), {
                      answers: s.answers ? "yes" : "no",
                    })}
                  />
                  {s.error ? <p className="mt-1 text-muted-foreground text-xs">{s.error}</p> : null}
                </TableCell>
                <TableCell className="font-mono text-xs">{s.serial ?? ""}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      ) : null}
    </div>
  );
}

/**
 * What the registrar needs for the zone to work: its name servers, the
 * host records of those inside the zone, and a check of what the parent
 * zone has, which asks servers outside this one only when someone asks.
 */
export function NameserversTab({ zone }: { zone: Zone }) {
  const intl = useIntl();
  const api = useApi();
  const check = useMutation({ mutationFn: () => checkDelegation(api, zone.id) });
  const nameservers = zone.status?.nameservers ?? zone.spec.nameservers ?? [];
  const glue = zone.status?.glue ?? [];
  const reverse = isReverseZone(zone.spec.name);
  const external = zone.spec.mode === "external";
  return (
    <div className="flex flex-col gap-4">
      <Card aria-labelledby="dns-ns-title">
        <CardHeader>
          <CardTitle id="dns-ns-title">{intl.formatMessage(m("dns.ns.title"))}</CardTitle>
          <CardDescription>
            {intl.formatMessage(
              m(external ? "dns.ns.helpExternal" : reverse ? "dns.ns.helpReverse" : "dns.ns.help"),
              { zone: zone.spec.name, provider: zone.status?.provider ?? "" },
            )}
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          {nameservers.length === 0 ? (
            <p className="text-muted-foreground text-sm">{intl.formatMessage(m("dns.ns.none"))}</p>
          ) : (
            <ul className="flex flex-col gap-1">
              {nameservers.map((ns) => (
                <li key={ns} className="flex items-center gap-2">
                  <code className="font-mono text-sm" translate="no">
                    {ns}
                  </code>
                  <CopyButton
                    value={ns}
                    label={intl.formatMessage(m("dns.ns.copy"), { name: ns })}
                  />
                </li>
              ))}
            </ul>
          )}
        </CardContent>
      </Card>
      {glue.length > 0 ? (
        <Card aria-labelledby="dns-glue-title">
          <CardHeader>
            <CardTitle id="dns-glue-title">{intl.formatMessage(m("dns.glue.title"))}</CardTitle>
            <CardDescription>
              {intl.formatMessage(m("dns.glue.help"), { zone: zone.spec.name })}
            </CardDescription>
          </CardHeader>
          <CardContent>
            <Table>
              <TableCaption className="sr-only">
                {intl.formatMessage(m("dns.glue.title"))}
              </TableCaption>
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead scope="col">{intl.formatMessage(m("dns.glue.host"))}</TableHead>
                  <TableHead scope="col">{intl.formatMessage(m("dns.glue.addresses"))}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {glue.map((g) => (
                  <TableRow key={g.name}>
                    <TableCell className="font-mono text-sm" translate="no">
                      {g.name}
                    </TableCell>
                    <TableCell>
                      <ul className="flex flex-col gap-1">
                        {(g.addresses ?? []).map((a) => (
                          <li key={a} className="flex items-center gap-2">
                            <code className="font-mono text-sm" translate="no">
                              {a}
                            </code>
                            <CopyButton
                              value={a}
                              label={intl.formatMessage(m("dns.ns.copy"), { name: a })}
                            />
                          </li>
                        ))}
                      </ul>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      ) : null}
      <Card aria-labelledby="dns-delegation-title">
        <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-3">
          <div className="flex flex-col gap-1">
            <CardTitle id="dns-delegation-title">
              {intl.formatMessage(m("dns.delegation.title"))}
            </CardTitle>
            <CardDescription>{intl.formatMessage(m("dns.delegation.help"))}</CardDescription>
          </div>
          <Button variant="outline" onClick={() => check.mutate()} busy={check.isPending}>
            <Radar aria-hidden="true" />
            {intl.formatMessage(m(check.data ? "dns.delegation.again" : "dns.delegation.check"))}
          </Button>
        </CardHeader>
        <CardContent>
          {check.isError ? (
            <ErrorState
              title={intl.formatMessage(m("dns.delegation.failed"))}
              error={check.error}
              onRetry={() => check.mutate()}
            />
          ) : check.data ? (
            <Report report={check.data} />
          ) : (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("dns.delegation.idle"))}
            </p>
          )}
        </CardContent>
      </Card>
    </div>
  );
}
