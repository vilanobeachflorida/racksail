import { Link } from "@tanstack/react-router";
import { KeyRound, Send } from "lucide-react";
import { type FormEvent, useId, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { phaseOf } from "@/app/screens/resources/kinds";
import { PhaseBadge } from "@/app/screens/resources/values";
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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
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
import { type TSIGAlgorithm, updateZone, useSecondaries, type Zone } from "../api";
import { ListField, listOf, listText, useFormState } from "../forms";
import { m } from "../i18n";
import { newTSIGKey } from "../model";
import { CopyButton, useDnsChange } from "../parts";

const tsigAlgorithms: readonly TSIGAlgorithm[] = [
  "hmac-sha256",
  "hmac-sha384",
  "hmac-sha512",
  "hmac-sha224",
  "hmac-sha1",
  "hmac-md5",
];

/** The secondaries of the server that copy a zone: the cluster's, and outside ones. */
function ServerSecondaries({ zone, onNotify }: { zone: Zone; onNotify: () => void }) {
  const intl = useIntl();
  const allowed = usePermission();
  const secondaries = useSecondaries();
  // A secondary lists the zones it copies by their IDs, or none for every zone.
  const copying = (secondaries.data ?? []).filter(
    (s) => !s.deletedAt && (!(s.spec.zones ?? []).length || (s.spec.zones ?? []).includes(zone.id)),
  );
  return (
    <Card aria-labelledby="dns-secondaries-title">
      <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-3">
        <div className="flex flex-col gap-1">
          <CardTitle id="dns-secondaries-title">
            {intl.formatMessage(m("dns.transfers.secondaries"))}
          </CardTitle>
          <CardDescription>
            {intl.formatMessage(m("dns.transfers.secondariesHelp"))}
          </CardDescription>
        </div>
        <div className="flex flex-wrap gap-2">
          {allowed("dns.zone.notify") ? (
            <Button variant="outline" size="sm" onClick={onNotify}>
              <Send aria-hidden="true" />
              {intl.formatMessage(m("dns.action.title"), { action: "notify" })}
            </Button>
          ) : null}
          {allowed("dns.secondary.read") ? (
            <Button variant="ghost" size="sm" asChild>
              <Link to="/dns/secondaries">{intl.formatMessage(m("dns.transfers.manage"))}</Link>
            </Button>
          ) : null}
        </div>
      </CardHeader>
      <CardContent>
        {secondaries.isPending ? (
          <Skeleton className="h-20 w-full" />
        ) : secondaries.isError ? (
          <ErrorState
            title={intl.formatMessage(m("dns.transfers.failed"))}
            error={secondaries.error}
            onRetry={() => void secondaries.refetch()}
          />
        ) : copying.length === 0 ? (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("dns.transfers.none"))}
          </p>
        ) : (
          <Table>
            <TableCaption className="sr-only">
              {intl.formatMessage(m("dns.transfers.secondaries"))}
            </TableCaption>
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead scope="col">{intl.formatMessage(m("dns.transfers.name"))}</TableHead>
                <TableHead scope="col">{intl.formatMessage(m("dns.transfers.type"))}</TableHead>
                <TableHead scope="col">
                  {intl.formatMessage(m("dns.transfers.addresses"))}
                </TableHead>
                <TableHead scope="col">
                  {intl.formatMessage(m("dns.transfers.answersAs"))}
                </TableHead>
                <TableHead scope="col">{intl.formatMessage(m("dns.transfers.state"))}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {copying.map((s) => (
                <TableRow key={s.id}>
                  <TableCell className="font-medium">{s.spec.title}</TableCell>
                  <TableCell>
                    <Badge variant="outline">
                      {intl.formatMessage(m("dns.transfers.kind"), { type: s.spec.type })}
                    </Badge>
                  </TableCell>
                  <TableCell className="font-mono text-xs" translate="no">
                    {(s.spec.addresses ?? []).join(", ")}
                  </TableCell>
                  <TableCell className="font-mono text-xs" translate="no">
                    {(s.spec.nameservers ?? []).join(", ")}
                  </TableCell>
                  <TableCell>
                    <PhaseBadge phase={phaseOf(s)} />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </CardContent>
    </Card>
  );
}

/**
 * Who copies the zone besides this server's own secondaries: outside
 * secondaries of this zone alone, the names they answer as, and the key
 * their transfers are signed with.
 */
function ZoneTransfers({ zone }: { zone: Zone }) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const change = useDnsChange();
  const formId = useId();
  const t = zone.spec.transfers;
  const form = useFormState(
    () => ({
      addresses: listText(t?.addresses),
      nameservers: listText(t?.nameservers),
      tsigName: t?.tsigName ?? "",
      algorithm: (t?.algorithm ?? "hmac-sha256") as TSIGAlgorithm,
    }),
    zone.spec,
  );
  const [key, setKey] = useState("");
  // A key made here is shown, to give the secondary service as well.
  const [made, setMade] = useState(false);
  const v = form.value;
  const may = allowed("dns.zone.update") && !zone.deletedAt;
  const keyNeeded = v.tsigName.trim() !== "" && !zone.spec.tsigKey && key.trim() === "";
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (keyNeeded) {
      return;
    }
    const addresses = listOf(v.addresses);
    const nameservers = listOf(v.nameservers);
    const tsigName = v.tsigName.trim();
    const transfers = {
      ...(addresses ? { addresses } : {}),
      ...(nameservers ? { nameservers } : {}),
      ...(tsigName ? { tsigName, algorithm: v.algorithm } : {}),
    };
    const spec: Record<string, unknown> = { ...zone.spec };
    if (Object.keys(transfers).length > 0) {
      spec.transfers = transfers;
    } else {
      delete spec.transfers;
    }
    if (!tsigName) {
      delete spec.tsigKey;
    }
    const secret = key.trim();
    change.start({
      title: intl.formatMessage(m("dns.transfers.saveTitle"), { zone: zone.spec.name }),
      send: (options) =>
        updateZone(
          api,
          zone.id,
          {
            spec: spec as Zone["spec"],
            revision: zone.revision,
            ...(secret && tsigName ? { secrets: { tsigKey: secret } } : {}),
          },
          options,
        ),
      carriesSecrets: secret !== "" && tsigName !== "",
      onApplied: () => {
        setKey("");
        setMade(false);
        form.reset();
      },
    });
  };
  return (
    <>
      <Form id={formId} onSubmit={submit}>
        <Card aria-labelledby={`${formId}-title`}>
          <CardHeader>
            <CardTitle id={`${formId}-title`}>
              {intl.formatMessage(m("dns.transfers.zone"))}
            </CardTitle>
            <CardDescription>{intl.formatMessage(m("dns.transfers.zoneHelp"))}</CardDescription>
          </CardHeader>
          <CardContent>
            <fieldset disabled={!may} className="flex flex-col gap-4">
              <ListField
                label={intl.formatMessage(m("dns.transfers.allowed"))}
                description={intl.formatMessage(m("dns.transfers.allowedHelp"))}
                value={v.addresses}
                onChange={(addresses) => form.set({ addresses })}
                placeholder={"216.218.133.2\n2001:470:600::2"}
              />
              <ListField
                label={intl.formatMessage(m("dns.transfers.extraNameservers"))}
                description={intl.formatMessage(m("dns.transfers.extraNameserversHelp"))}
                value={v.nameservers}
                onChange={(nameservers) => form.set({ nameservers })}
                placeholder={"ns2.he.net\nns3.he.net"}
              />
              <Field
                label={intl.formatMessage(m("dns.transfers.tsigName"))}
                description={intl.formatMessage(m("dns.transfers.tsigNameHelp"))}
              >
                <Input
                  value={v.tsigName}
                  onChange={(e) => form.set({ tsigName: e.target.value })}
                  className="max-w-md font-mono"
                  spellCheck={false}
                  translate="no"
                />
              </Field>
              {v.tsigName.trim() ? (
                <>
                  <Field label={intl.formatMessage(m("dns.transfers.algorithm"))}>
                    {(control) => (
                      <Select
                        value={v.algorithm}
                        onValueChange={(a) => form.set({ algorithm: a as TSIGAlgorithm })}
                      >
                        <SelectTrigger {...control} className="max-w-md">
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          {tsigAlgorithms.map((a) => (
                            <SelectItem key={a} value={a}>
                              <span translate="no">{a}</span>
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    )}
                  </Field>
                  <Field
                    label={intl.formatMessage(m("dns.transfers.key"))}
                    description={intl.formatMessage(
                      m(zone.spec.tsigKey ? "dns.transfers.keyKept" : "dns.transfers.keyHelp"),
                    )}
                    error={
                      keyNeeded ? intl.formatMessage(m("dns.transfers.keyMissing")) : undefined
                    }
                  >
                    <Input
                      type={made ? "text" : "password"}
                      value={key}
                      onChange={(e) => {
                        setKey(e.target.value);
                        setMade(false);
                      }}
                      autoComplete="off"
                      className="max-w-md font-mono"
                      spellCheck={false}
                      translate="no"
                    />
                  </Field>
                  <div className="flex flex-wrap items-center gap-2">
                    <Button
                      variant="outline"
                      size="sm"
                      onClick={() => {
                        setKey(newTSIGKey(v.algorithm));
                        setMade(true);
                      }}
                    >
                      <KeyRound aria-hidden="true" />
                      {intl.formatMessage(m("dns.transfers.makeKey"))}
                    </Button>
                    {made ? (
                      <>
                        <CopyButton
                          value={key}
                          label={intl.formatMessage(m("dns.transfers.copyKey"))}
                        />
                        <p className="text-muted-foreground text-sm">
                          {intl.formatMessage(m("dns.transfers.madeKey"))}
                        </p>
                      </>
                    ) : null}
                  </div>
                </>
              ) : null}
            </fieldset>
          </CardContent>
        </Card>
        {may ? (
          <div className="mt-4 flex justify-end gap-2">
            <Button
              variant="outline"
              onClick={() => {
                setKey("");
                setMade(false);
                form.reset();
              }}
              disabled={!form.dirty && key === ""}
            >
              {intl.formatMessage(m("dns.form.reset"))}
            </Button>
            <Button type="submit" disabled={(!form.dirty && key === "") || keyNeeded}>
              {intl.formatMessage(m("dns.action.preview"))}
            </Button>
          </div>
        ) : null}
      </Form>
      {change.dialog}
    </>
  );
}

/** Who copies a zone: the server's secondaries, and outside ones of this zone alone. */
export function TransfersTab({ zone, onNotify }: { zone: Zone; onNotify: () => void }) {
  return (
    <div className="flex flex-col gap-4">
      <ServerSecondaries zone={zone} onNotify={onNotify} />
      <ZoneTransfers zone={zone} />
    </div>
  );
}
