import { CircleCheck, CircleDashed, Plus, RefreshCw, Trash2 } from "lucide-react";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { runAction, updateResource } from "@/app/screens/resources/api";
import type { Kind } from "@/app/screens/resources/kinds";
import { ChangeDialog, useChangeFlow } from "@/app/settings/change-flow";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { useApi } from "@/lib/api/context";
import { type Site, type SiteSpec, useSiteDNS } from "../api";
import { m } from "../messages";
import { Section } from "../parts";

const domainPattern = /^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$/;
const wwwModes = ["apex", "www", "both", "off"] as const;

/** The site's domains: whether each is verified and points here, and the records to make. */
export function Domains({ site, kind }: { site: Site; kind: Kind }) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const flow = useChangeFlow();
  const [adding, setAdding] = useState("");
  const [invalid, setInvalid] = useState(false);
  const [checkRecords, setCheckRecords] = useState(false);
  const dns = useSiteDNS(site.id, checkRecords);
  const mayUpdate = allowed(`${kind.name}.update`);
  const domains = site.spec.domains ?? [];
  const status = new Map((site.status?.domains ?? []).map((d) => [d.name, d]));

  const change = (spec: SiteSpec) =>
    void flow.preview((dryRun) =>
      updateResource(api, kind, site.id, { spec, revision: site.revision }, { dryRun }),
    );
  const add = (e: FormEvent) => {
    e.preventDefault();
    const name = adding.trim().toLowerCase();
    if (!domainPattern.test(name)) {
      setInvalid(true);
      return;
    }
    setInvalid(false);
    setAdding("");
    change({ ...site.spec, domains: [...domains, { name }] });
  };

  return (
    <div className="flex flex-col gap-8">
      <Section
        title={intl.formatMessage(m("web.domains.title"))}
        description={intl.formatMessage(m("web.domains.help"))}
        actions={
          allowed(`${kind.name}.verify_domains`) ? (
            <Button
              variant="outline"
              busy={flow.busy}
              onClick={() =>
                void flow.preview((dryRun) =>
                  runAction(api, kind, site.id, "verify_domains", undefined, { dryRun }),
                )
              }
            >
              <RefreshCw aria-hidden="true" />
              {intl.formatMessage(m("web.domains.check"))}
            </Button>
          ) : null
        }
      >
        {domains.length === 0 ? (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("web.domains.none"), { url: site.status?.url ?? "" })}
          </p>
        ) : (
          <ul className="flex flex-col divide-y divide-border rounded-lg border border-border">
            {domains.map((d, i) => {
              const s = status.get(d.name);
              return (
                <li key={d.name} className="flex flex-wrap items-center gap-3 p-3">
                  {s?.verified ? (
                    <CircleCheck className="size-4 text-success" aria-hidden="true" />
                  ) : (
                    <CircleDashed className="size-4 text-muted-foreground" aria-hidden="true" />
                  )}
                  <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                    <span className="truncate font-medium text-sm">{d.name}</span>
                    <span className="text-muted-foreground text-xs">
                      {s?.verified
                        ? intl.formatMessage(m("web.domains.verified"), {
                            method: s.method || "dns",
                          })
                        : intl.formatMessage(m("web.domains.waiting"), { token: s?.token ?? "" })}
                    </span>
                  </span>
                  {d.redirect ? (
                    <Badge variant="neutral">
                      {intl.formatMessage(m("web.domains.redirects"))}
                    </Badge>
                  ) : null}
                  {s?.pointing ? (
                    <Badge variant="success">{intl.formatMessage(m("web.domains.pointing"))}</Badge>
                  ) : (
                    <Badge variant="warning">
                      {intl.formatMessage(m("web.domains.notPointing"))}
                    </Badge>
                  )}
                  {mayUpdate && domains.length > 1 ? (
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      aria-label={intl.formatMessage(m("web.domains.remove"), { domain: d.name })}
                      onClick={() =>
                        change({ ...site.spec, domains: domains.filter((_, j) => j !== i) })
                      }
                    >
                      <Trash2 aria-hidden="true" />
                    </Button>
                  ) : null}
                </li>
              );
            })}
          </ul>
        )}
        {mayUpdate ? (
          <form className="flex flex-wrap items-start gap-2" onSubmit={add} noValidate>
            <div className="flex min-w-64 flex-1 flex-col gap-1">
              <Input
                value={adding}
                onChange={(e) => setAdding(e.target.value)}
                placeholder="example.com"
                aria-label={intl.formatMessage(m("web.domains.add"))}
                aria-invalid={invalid}
              />
              {invalid ? (
                <p className="text-danger text-xs">
                  {intl.formatMessage(m("web.domains.invalid"))}
                </p>
              ) : null}
            </div>
            <Button type="submit" variant="outline">
              <Plus aria-hidden="true" />
              {intl.formatMessage(m("web.domains.add"))}
            </Button>
            <Select
              value={site.spec.www ?? "apex"}
              onValueChange={(www) => change({ ...site.spec, www: www as SiteSpec["www"] })}
            >
              <SelectTrigger className="w-64" aria-label={intl.formatMessage(m("web.domains.www"))}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {wwwModes.map((w) => (
                  <SelectItem key={w} value={w}>
                    {intl.formatMessage(m("web.domains.wwwMode"), { mode: w })}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </form>
        ) : null}
      </Section>

      <Section
        title={intl.formatMessage(m("web.domains.records"))}
        description={intl.formatMessage(m("web.domains.recordsHelp"))}
        actions={
          checkRecords ? null : (
            <Button variant="outline" onClick={() => setCheckRecords(true)}>
              {intl.formatMessage(m("web.domains.lookUp"))}
            </Button>
          )
        }
      >
        {!checkRecords ? null : dns.isPending ? (
          <Skeleton className="h-32 w-full" />
        ) : (
          <table className="w-full text-sm">
            <thead className="text-muted-foreground text-xs">
              <tr>
                <th className="py-2 text-start font-medium">
                  {intl.formatMessage(m("web.domains.recordName"))}
                </th>
                <th className="py-2 text-start font-medium">
                  {intl.formatMessage(m("web.domains.recordType"))}
                </th>
                <th className="py-2 text-start font-medium">
                  {intl.formatMessage(m("web.domains.recordValue"))}
                </th>
                <th className="py-2 text-start font-medium">
                  {intl.formatMessage(m("web.domains.recordState"))}
                </th>
              </tr>
            </thead>
            <tbody className="divide-y divide-border">
              {(dns.data?.records ?? []).map((r) => (
                <tr key={`${r.name}${r.type}${r.value}`}>
                  <td className="break-all py-2 font-mono text-xs">{r.name}</td>
                  <td className="py-2">{r.type}</td>
                  <td className="break-all py-2 font-mono text-xs">{r.value}</td>
                  <td className="py-2">
                    {r.hosted ? (
                      <Badge variant="neutral">{intl.formatMessage(m("web.domains.hosted"))}</Badge>
                    ) : r.found ? (
                      <Badge variant="success">{intl.formatMessage(m("web.domains.found"))}</Badge>
                    ) : (
                      <Badge variant="warning">
                        {intl.formatMessage(m("web.domains.missing"))}
                      </Badge>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </Section>
      <ChangeDialog flow={flow} />
    </div>
  );
}
