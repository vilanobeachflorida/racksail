import { useMutation } from "@tanstack/react-query";
import { Radar } from "lucide-react";
import { type FormEvent, useEffect, useId, useRef, useState } from "react";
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
import { Badge } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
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
import { useFormat } from "@/lib/format";
import { checkPropagation, type PropagationReport, type RecordType, type Zone } from "../api";
import { m } from "../i18n";
import { apex, isRecordType, relativeName } from "../model";
import { TypeSelect } from "../parts";

const statusVariant = {
  match: "success",
  differs: "warning",
  missing: "danger",
  error: "outline",
} as const;

/** What each server answered, beside what the zone has. */
function Answers({ report }: { report: PropagationReport }) {
  const intl = useIntl();
  const f = useFormat();
  const answers = report.answers ?? [];
  const matching = answers.filter((a) => a.status === "match").length;
  return (
    <div className="flex flex-col gap-3">
      <p className="text-sm">
        {intl.formatMessage(m("dns.propagation.summary"), {
          name: report.name,
          type: report.type,
          matching,
          total: answers.length,
        })}
      </p>
      <div className="flex flex-col gap-1">
        <p className="text-muted-foreground text-xs">
          {intl.formatMessage(m("dns.propagation.expected"))}
        </p>
        {(report.expected ?? []).length === 0 ? (
          <p className="text-sm">{intl.formatMessage(m("dns.propagation.expectedNone"))}</p>
        ) : (
          <ul className="flex flex-col">
            {(report.expected ?? []).map((v) => (
              <li key={v} className="break-all font-mono text-xs" translate="no">
                {v}
              </li>
            ))}
          </ul>
        )}
      </div>
      <Table>
        <TableCaption className="sr-only">
          {intl.formatMessage(m("dns.propagation.caption"), { name: report.name })}
        </TableCaption>
        <TableHeader>
          <TableRow className="hover:bg-transparent">
            <TableHead scope="col">{intl.formatMessage(m("dns.propagation.server"))}</TableHead>
            <TableHead scope="col">{intl.formatMessage(m("dns.propagation.status"))}</TableHead>
            <TableHead scope="col">{intl.formatMessage(m("dns.propagation.answer"))}</TableHead>
            <TableHead scope="col">{intl.formatMessage(m("dns.propagation.ttl"))}</TableHead>
            <TableHead scope="col">{intl.formatMessage(m("dns.propagation.time"))}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {answers.map((a) => (
            <TableRow key={`${a.server}:${a.address}`}>
              <TableCell>
                <span className="flex flex-col">
                  <span className="font-medium" translate="no">
                    {a.server}
                  </span>
                  <span className="font-mono text-muted-foreground text-xs" translate="no">
                    {a.address}
                  </span>
                  {a.authoritative ? (
                    <span className="text-muted-foreground text-xs">
                      {intl.formatMessage(m("dns.propagation.authoritative"))}
                    </span>
                  ) : null}
                </span>
              </TableCell>
              <TableCell>
                <Badge variant={statusVariant[a.status]}>
                  {intl.formatMessage(m("dns.propagation.state"), { status: a.status })}
                </Badge>
              </TableCell>
              <TableCell>
                {a.error ? (
                  <span className="text-muted-foreground text-xs">{a.error}</span>
                ) : (
                  <ul className="flex flex-col">
                    {(a.values ?? []).map((v) => (
                      <li key={v} className="break-all font-mono text-xs" translate="no">
                        {v}
                      </li>
                    ))}
                  </ul>
                )}
              </TableCell>
              <TableCell className="whitespace-nowrap">
                {a.ttl !== undefined ? f.duration(a.ttl) : ""}
              </TableCell>
              <TableCell className="whitespace-nowrap">
                {intl.formatMessage(m("dns.propagation.ms"), { ms: a.milliseconds })}
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      <p className="text-muted-foreground text-xs">
        {intl.formatMessage(m("dns.propagation.checkedAt"), {
          when: <When key="when" time={report.checkedAt} />,
        })}
      </p>
    </div>
  );
}

/**
 * Asks the zone's name servers and public resolvers what they answer for
 * a name, to see whether a change has reached them. It queries servers
 * outside this one, so it only runs when someone asks.
 */
export function PropagationTab({
  zone,
  name: askedName,
  type: askedType,
}: {
  zone: Zone;
  name?: string;
  type?: string;
}) {
  const intl = useIntl();
  const api = useApi();
  const formId = useId();
  const [name, setName] = useState(askedName ?? apex);
  const [type, setType] = useState<RecordType>(
    askedType && isRecordType(askedType) ? askedType : "A",
  );
  const check = useMutation({
    mutationFn: (q: { name: string; type: RecordType }) =>
      checkPropagation(api, zone.id, q.name, q.type),
  });
  // Opened from a record's own button, which is asking for this check.
  const asked = useRef(false);
  const { mutate } = check;
  useEffect(() => {
    if (asked.current || !askedName || !askedType || !isRecordType(askedType)) {
      return;
    }
    asked.current = true;
    mutate({ name: askedName, type: askedType });
  }, [askedName, askedType, mutate]);
  const submit = (event: FormEvent) => {
    event.preventDefault();
    const rel = relativeName(name, zone.spec.name);
    setName(rel);
    check.mutate({ name: rel, type });
  };
  return (
    <Card aria-labelledby="dns-propagation-title">
      <CardHeader>
        <CardTitle id="dns-propagation-title">
          {intl.formatMessage(m("dns.propagation.title"))}
        </CardTitle>
        <CardDescription>{intl.formatMessage(m("dns.propagation.help"))}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <Form id={formId} onSubmit={submit} className="flex flex-wrap items-end gap-3">
          <Field label={intl.formatMessage(m("dns.records.name"))} className="w-64">
            <Input
              value={name}
              onChange={(e) => setName(e.target.value)}
              spellCheck={false}
              autoCapitalize="none"
              translate="no"
            />
          </Field>
          <Field label={intl.formatMessage(m("dns.records.type"))}>
            {(control) => (
              <TypeSelect
                value={type}
                onChange={setType}
                label={intl.formatMessage(m("dns.records.type"))}
                className="w-32"
                {...(control.id ? { id: control.id } : {})}
              />
            )}
          </Field>
          <Button type="submit" busy={check.isPending}>
            <Radar aria-hidden="true" />
            {intl.formatMessage(m("dns.propagation.check"))}
          </Button>
        </Form>
        {check.isError ? (
          <ErrorState title={intl.formatMessage(m("dns.propagation.failed"))} error={check.error} />
        ) : check.data ? (
          <Answers report={check.data} />
        ) : null}
      </CardContent>
    </Card>
  );
}
