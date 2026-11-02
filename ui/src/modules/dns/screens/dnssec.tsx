import { KeyRound, ShieldOff } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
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
import { EmptyState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import type { Zone, ZoneAction } from "../api";
import { m } from "../i18n";
import { algorithmNames, digestNames, parseDS } from "../model";
import { CopyButton } from "../parts";

/** A DS record, whole and in the parts registrars ask for. */
function DSRecord({ ds, waiting }: { ds: string; waiting?: boolean }) {
  const intl = useIntl();
  const parts = parseDS(ds);
  const field = (term: string, value: string) => (
    <div className="contents">
      <dt className="text-muted-foreground text-xs">{term}</dt>
      <dd className="break-all font-mono text-xs" translate="no">
        {value}
      </dd>
    </div>
  );
  return (
    <div className="flex flex-col gap-2 rounded-md border border-border p-3">
      <div className="flex items-start justify-between gap-2">
        <code className="break-all font-mono text-sm" translate="no">
          {ds}
        </code>
        <div className="flex shrink-0 items-center gap-1">
          {waiting ? (
            <Badge variant="warning">{intl.formatMessage(m("dns.dnssec.new"))}</Badge>
          ) : null}
          <CopyButton value={ds} label={intl.formatMessage(m("dns.dnssec.copyDS"))} />
        </div>
      </div>
      {parts ? (
        <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1">
          {field(intl.formatMessage(m("dns.dnssec.keyTag")), String(parts.keyTag))}
          {field(
            intl.formatMessage(m("dns.dnssec.algorithm")),
            `${parts.algorithm}${algorithmNames[parts.algorithm] ? ` (${algorithmNames[parts.algorithm]})` : ""}`,
          )}
          {field(
            intl.formatMessage(m("dns.dnssec.digestType")),
            `${parts.digestType}${digestNames[parts.digestType] ? ` (${digestNames[parts.digestType]})` : ""}`,
          )}
          {field(intl.formatMessage(m("dns.dnssec.digest")), parts.digest)}
        </dl>
      ) : null}
    </div>
  );
}

/** A zone's signing: its keys, the DS records its registrar needs, and rollovers. */
export function DnssecTab({ zone, onAction }: { zone: Zone; onAction: (a: ZoneAction) => void }) {
  const intl = useIntl();
  const allowed = usePermission();
  const s = zone.status?.dnssec;
  if (zone.spec.dnssec?.disabled) {
    return (
      <EmptyState
        icon={ShieldOff}
        title={intl.formatMessage(m("dns.dnssec.offTitle"))}
        description={intl.formatMessage(m("dns.dnssec.offHelp"))}
      />
    );
  }
  if (!s?.signed) {
    return (
      <EmptyState
        icon={KeyRound}
        title={intl.formatMessage(m("dns.dnssec.notYetTitle"))}
        description={intl.formatMessage(m("dns.dnssec.notYetHelp"))}
      />
    );
  }
  const may = (a: ZoneAction) => allowed(`dns.zone.${a}`);
  const keys = s.keys ?? [];
  return (
    <div className="flex flex-col gap-4">
      {s.waiting ? (
        <Alert
          tone="warning"
          title={intl.formatMessage(m("dns.dnssec.waitingTitle"))}
          actions={
            may("confirm_ds") ? (
              <Button size="sm" onClick={() => onAction("confirm_ds")}>
                {intl.formatMessage(m("dns.action.title"), { action: "confirm_ds" })}
              </Button>
            ) : null
          }
        >
          {intl.formatMessage(m("dns.dnssec.waitingSteps"), { zone: zone.spec.name })}
        </Alert>
      ) : null}
      <Card aria-labelledby="dns-ds-title">
        <CardHeader>
          <CardTitle id="dns-ds-title">{intl.formatMessage(m("dns.dnssec.dsTitle"))}</CardTitle>
          <CardDescription>
            {intl.formatMessage(m("dns.dnssec.dsHelp"), { zone: zone.spec.name })}
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-3">
          {(s.waitingDs ?? []).map((ds) => (
            <DSRecord key={`waiting:${ds}`} ds={ds} waiting />
          ))}
          {(s.ds ?? []).map((ds) => (
            <DSRecord key={ds} ds={ds} />
          ))}
          {(s.ds ?? []).length + (s.waitingDs ?? []).length === 0 ? (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("dns.dnssec.noDS"))}
            </p>
          ) : null}
          {s.checkedAt ? (
            <p className="text-muted-foreground text-xs">
              {intl.formatMessage(m("dns.dnssec.checked"), {
                when: <When key="when" time={s.checkedAt} />,
              })}
            </p>
          ) : null}
        </CardContent>
      </Card>
      <Card aria-labelledby="dns-keys-title">
        <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-3">
          <div className="flex flex-col gap-1">
            <CardTitle id="dns-keys-title">
              {intl.formatMessage(m("dns.dnssec.keysTitle"))}
            </CardTitle>
            <CardDescription>
              {intl.formatMessage(m("dns.dnssec.keysHelp"), {
                algorithm: s.algorithm ?? "",
                zsk: zone.spec.dnssec?.zskLifetimeDays ?? 90,
                ksk: zone.spec.dnssec?.kskLifetimeDays ?? 0,
              })}
            </CardDescription>
          </div>
          <div className="flex flex-wrap gap-2">
            {may("sign") ? (
              <Button size="sm" variant="outline" onClick={() => onAction("sign")}>
                {intl.formatMessage(m("dns.action.title"), { action: "sign" })}
              </Button>
            ) : null}
            {may("roll_zsk") ? (
              <Button size="sm" variant="outline" onClick={() => onAction("roll_zsk")}>
                {intl.formatMessage(m("dns.action.title"), { action: "roll_zsk" })}
              </Button>
            ) : null}
            {may("roll_ksk") ? (
              <Button size="sm" variant="outline" onClick={() => onAction("roll_ksk")}>
                {intl.formatMessage(m("dns.action.title"), { action: "roll_ksk" })}
              </Button>
            ) : null}
          </div>
        </CardHeader>
        <CardContent>
          <Table>
            <TableCaption className="sr-only">
              {intl.formatMessage(m("dns.dnssec.keysTitle"))}
            </TableCaption>
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead scope="col">{intl.formatMessage(m("dns.dnssec.keyTag"))}</TableHead>
                <TableHead scope="col">{intl.formatMessage(m("dns.dnssec.role"))}</TableHead>
                <TableHead scope="col">{intl.formatMessage(m("dns.dnssec.algorithm"))}</TableHead>
                <TableHead scope="col">{intl.formatMessage(m("dns.dnssec.keyState"))}</TableHead>
                <TableHead scope="col">{intl.formatMessage(m("dns.dnssec.created"))}</TableHead>
                <TableHead scope="col">{intl.formatMessage(m("dns.dnssec.active"))}</TableHead>
                <TableHead scope="col">{intl.formatMessage(m("dns.dnssec.retires"))}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {keys.map((k) => (
                <TableRow key={`${k.tag}:${k.ksk}`}>
                  <TableCell className="font-mono" translate="no">
                    {k.tag}
                  </TableCell>
                  <TableCell>
                    {intl.formatMessage(m("dns.dnssec.roleName"), { ksk: k.ksk ? "yes" : "no" })}
                  </TableCell>
                  <TableCell translate="no">
                    {algorithmNames[k.algorithm] ?? String(k.algorithm)}
                  </TableCell>
                  <TableCell>
                    <Badge
                      variant={
                        k.state === "active"
                          ? "success"
                          : k.state === "ready"
                            ? "warning"
                            : "outline"
                      }
                    >
                      {intl.formatMessage(m("dns.dnssec.state"), { state: k.state })}
                    </Badge>
                  </TableCell>
                  <TableCell>
                    <When time={k.createdAt} />
                  </TableCell>
                  <TableCell>
                    <When time={k.activeAt} />
                  </TableCell>
                  <TableCell>
                    <When time={k.retireAt} />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </CardContent>
      </Card>
    </div>
  );
}
