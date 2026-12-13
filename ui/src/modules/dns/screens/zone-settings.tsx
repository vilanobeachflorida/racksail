import { type FormEvent, useId } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Checkbox } from "@/design/components/ui/choice";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input, Textarea } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { useApi } from "@/lib/api/context";
import { type Algorithm, updateZone, type Zone, type ZoneSpec } from "../api";
import {
  invalidNumber,
  ListField,
  listOf,
  listText,
  NumberField,
  numberText,
  useFormState,
  useNumberError,
  wholeNumber,
} from "../forms";
import { m } from "../i18n";
import { useDnsChange } from "../parts";

/** The signing algorithms a zone can choose, strongest default first. */
export const algorithms: readonly Algorithm[] = [
  "ecdsap256sha256",
  "ecdsap384sha384",
  "ed25519",
  "ed448",
  "rsasha256",
  "rsasha512",
];

interface Values {
  ttl: string;
  contact: string;
  nameservers: string;
  note: string;
  signed: boolean;
  algorithm: Algorithm | "";
  nsec3: boolean;
  zsk: string;
  ksk: string;
  refresh: string;
  retry: string;
  expire: string;
  minimum: string;
}

function valuesOf(spec: ZoneSpec): Values {
  return {
    ttl: numberText(spec.ttl),
    contact: spec.contact ?? "",
    nameservers: listText(spec.nameservers),
    note: spec.note ?? "",
    signed: !spec.dnssec?.disabled,
    algorithm: spec.dnssec?.algorithm ?? "",
    nsec3: spec.dnssec?.nsec3 === true,
    zsk: numberText(spec.dnssec?.zskLifetimeDays),
    ksk: numberText(spec.dnssec?.kskLifetimeDays),
    refresh: numberText(spec.soa?.refresh),
    retry: numberText(spec.soa?.retry),
    expire: numberText(spec.soa?.expire),
    minimum: numberText(spec.soa?.minimum),
  };
}

/** The zone's spec with the form's values; what the form doesn't show stays as it is. */
function specOf(spec: ZoneSpec, v: Values): ZoneSpec {
  const n = wholeNumber;
  const out: Record<string, unknown> = { ...spec };
  const put = (key: string, value: unknown) => {
    if (value === undefined || value === "") {
      delete out[key];
    } else {
      out[key] = value;
    }
  };
  put("ttl", n(v.ttl));
  put("contact", v.contact.trim());
  put("nameservers", listOf(v.nameservers));
  put("note", v.note.trim());
  if (spec.mode !== "external") {
    const dnssec = {
      ...(v.signed ? {} : { disabled: true }),
      ...(v.algorithm ? { algorithm: v.algorithm } : {}),
      ...(v.nsec3 ? { nsec3: true } : {}),
      ...(n(v.zsk) ? { zskLifetimeDays: n(v.zsk) } : {}),
      ...(n(v.ksk) ? { kskLifetimeDays: n(v.ksk) } : {}),
    };
    put("dnssec", Object.keys(dnssec).length > 0 ? dnssec : undefined);
    const soa = {
      ...(n(v.refresh) ? { refresh: n(v.refresh) } : {}),
      ...(n(v.retry) ? { retry: n(v.retry) } : {}),
      ...(n(v.expire) ? { expire: n(v.expire) } : {}),
      ...(n(v.minimum) ? { minimum: n(v.minimum) } : {}),
    };
    put("soa", Object.keys(soa).length > 0 ? soa : undefined);
  }
  return out as ZoneSpec;
}

/** A zone's own settings: its TTL, contact, name servers, signing and SOA timers. */
export function ZoneSettingsTab({ zone }: { zone: Zone }) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const change = useDnsChange();
  const form = useFormState(() => valuesOf(zone.spec), zone.spec);
  const numberError = useNumberError();
  const formId = useId();
  const v = form.value;
  const may = allowed("dns.zone.update") && !zone.deletedAt;
  const primary = zone.spec.mode !== "external";
  const invalid = [v.ttl, v.zsk, v.ksk, v.refresh, v.retry, v.expire, v.minimum].some(
    invalidNumber,
  );

  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (invalid) {
      return;
    }
    const spec = specOf(zone.spec, v);
    change.start({
      title: intl.formatMessage(m("dns.settings.zoneTitle"), { zone: zone.spec.name }),
      send: (options) => updateZone(api, zone.id, { spec, revision: zone.revision }, options),
      onApplied: form.reset,
    });
  };

  return (
    <>
      <Form id={formId} onSubmit={submit} className="flex flex-col gap-4">
        <fieldset disabled={!may} className="flex flex-col gap-4">
          <Card aria-labelledby={`${formId}-zone`}>
            <CardHeader>
              <CardTitle id={`${formId}-zone`}>
                {intl.formatMessage(m("dns.settings.zone"))}
              </CardTitle>
            </CardHeader>
            <CardContent className="flex flex-col gap-4">
              <NumberField
                label={intl.formatMessage(m("dns.settings.ttl"))}
                description={intl.formatMessage(m("dns.settings.ttlHelp"))}
                value={v.ttl}
                onChange={(ttl) => form.set({ ttl })}
                placeholder="3600"
                error={numberError(v.ttl)}
              />
              <Field
                label={intl.formatMessage(m("dns.settings.contact"))}
                description={intl.formatMessage(m("dns.settings.contactHelp"))}
              >
                <Input
                  type="email"
                  value={v.contact}
                  onChange={(e) => form.set({ contact: e.target.value })}
                  className="max-w-md"
                  placeholder="hostmaster@example.com"
                  translate="no"
                />
              </Field>
              <ListField
                label={intl.formatMessage(m("dns.settings.nameservers"))}
                description={intl.formatMessage(m("dns.settings.nameserversHelp"))}
                value={v.nameservers}
                onChange={(nameservers) => form.set({ nameservers })}
                placeholder={"ns1.example.net\nns2.example.net"}
              />
              <Field label={intl.formatMessage(m("dns.settings.note"))}>
                <Textarea
                  value={v.note}
                  onChange={(e) => form.set({ note: e.target.value })}
                  rows={2}
                  className="max-w-md"
                />
              </Field>
            </CardContent>
          </Card>
          {primary ? (
            <Card aria-labelledby={`${formId}-dnssec`}>
              <CardHeader>
                <CardTitle id={`${formId}-dnssec`}>
                  {intl.formatMessage(m("dns.settings.dnssec"))}
                </CardTitle>
                <CardDescription>
                  {intl.formatMessage(m("dns.settings.dnssecHelp"))}
                </CardDescription>
              </CardHeader>
              <CardContent className="flex flex-col gap-4">
                <div className="flex items-start gap-2">
                  <Checkbox
                    id={`${formId}-signed`}
                    checked={v.signed}
                    onCheckedChange={(c) => form.set({ signed: c === true })}
                  />
                  <div className="flex flex-col gap-0.5">
                    <Label htmlFor={`${formId}-signed`}>
                      {intl.formatMessage(m("dns.settings.signed"))}
                    </Label>
                    <p className="text-muted-foreground text-xs">
                      {intl.formatMessage(m("dns.settings.signedHelp"))}
                    </p>
                  </div>
                </div>
                {v.signed ? (
                  <>
                    <Field
                      label={intl.formatMessage(m("dns.settings.algorithm"))}
                      description={intl.formatMessage(m("dns.settings.algorithmHelp"))}
                    >
                      {(control) => (
                        <Select
                          value={v.algorithm || "default"}
                          onValueChange={(a) =>
                            form.set({ algorithm: a === "default" ? "" : (a as Algorithm) })
                          }
                        >
                          <SelectTrigger {...control} className="max-w-md">
                            <SelectValue />
                          </SelectTrigger>
                          <SelectContent>
                            <SelectItem value="default">
                              {intl.formatMessage(m("dns.settings.algorithmDefault"))}
                            </SelectItem>
                            {algorithms.map((a) => (
                              <SelectItem key={a} value={a}>
                                <span translate="no">{a.toUpperCase()}</span>
                              </SelectItem>
                            ))}
                          </SelectContent>
                        </Select>
                      )}
                    </Field>
                    <div className="flex items-start gap-2">
                      <Checkbox
                        id={`${formId}-nsec3`}
                        checked={v.nsec3}
                        onCheckedChange={(c) => form.set({ nsec3: c === true })}
                      />
                      <div className="flex flex-col gap-0.5">
                        <Label htmlFor={`${formId}-nsec3`}>
                          {intl.formatMessage(m("dns.settings.nsec3"))}
                        </Label>
                        <p className="text-muted-foreground text-xs">
                          {intl.formatMessage(m("dns.settings.nsec3Help"))}
                        </p>
                      </div>
                    </div>
                    <div className="flex flex-wrap gap-4">
                      <NumberField
                        label={intl.formatMessage(m("dns.settings.zsk"))}
                        description={intl.formatMessage(m("dns.settings.zskHelp"))}
                        value={v.zsk}
                        onChange={(zsk) => form.set({ zsk })}
                        placeholder="90"
                        error={numberError(v.zsk)}
                      />
                      <NumberField
                        label={intl.formatMessage(m("dns.settings.ksk"))}
                        description={intl.formatMessage(m("dns.settings.kskHelp"))}
                        value={v.ksk}
                        onChange={(ksk) => form.set({ ksk })}
                        error={numberError(v.ksk)}
                      />
                    </div>
                  </>
                ) : null}
              </CardContent>
            </Card>
          ) : null}
          {primary ? (
            <Card aria-labelledby={`${formId}-soa`}>
              <CardHeader>
                <CardTitle id={`${formId}-soa`}>
                  {intl.formatMessage(m("dns.settings.soa"))}
                </CardTitle>
                <CardDescription>{intl.formatMessage(m("dns.settings.soaHelp"))}</CardDescription>
              </CardHeader>
              <CardContent className="flex flex-wrap gap-4">
                <NumberField
                  label={intl.formatMessage(m("dns.settings.refresh"))}
                  value={v.refresh}
                  onChange={(refresh) => form.set({ refresh })}
                  placeholder="3600"
                  error={numberError(v.refresh)}
                />
                <NumberField
                  label={intl.formatMessage(m("dns.settings.retry"))}
                  value={v.retry}
                  onChange={(retry) => form.set({ retry })}
                  placeholder="600"
                  error={numberError(v.retry)}
                />
                <NumberField
                  label={intl.formatMessage(m("dns.settings.expire"))}
                  value={v.expire}
                  onChange={(expire) => form.set({ expire })}
                  placeholder="1209600"
                  error={numberError(v.expire)}
                />
                <NumberField
                  label={intl.formatMessage(m("dns.settings.minimum"))}
                  value={v.minimum}
                  onChange={(minimum) => form.set({ minimum })}
                  placeholder="3600"
                  error={numberError(v.minimum)}
                />
              </CardContent>
            </Card>
          ) : null}
        </fieldset>
        {may ? (
          <div className="flex justify-end gap-2">
            <Button variant="outline" onClick={form.reset} disabled={!form.dirty}>
              {intl.formatMessage(m("dns.form.reset"))}
            </Button>
            <Button type="submit" disabled={!form.dirty || invalid}>
              {intl.formatMessage(m("dns.action.preview"))}
            </Button>
          </div>
        ) : null}
      </Form>
      {change.dialog}
    </>
  );
}
