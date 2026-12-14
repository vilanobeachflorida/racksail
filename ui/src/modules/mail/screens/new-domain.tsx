import { useNavigate, useSearch } from "@tanstack/react-router";
import { AtSign } from "lucide-react";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { NoAccountYet } from "@/app/identity/no-account";
import { createResource } from "@/app/screens/resources/api";
import { isForbidden } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { useApi } from "@/lib/api/context";
import { type DomainSpec, kinds } from "../api";
import {
  AccountField,
  ChoiceField,
  ListField,
  lines,
  numberOrUndefined,
  TextField,
  useAccounts,
} from "../forms";
import { withMessages } from "../i18n";
import { t } from "../messages";
import { MailPage, problemAt, Section, useAdvanced, useKind, useMailFlow } from "../parts";

type Policy = NonNullable<NonNullable<DomainSpec["dmarc"]>["policy"]>;
type STSMode = NonNullable<NonNullable<DomainSpec["mtaSts"]>["mode"]>;

/** The spec's fields the Advanced section holds. */
const advancedFields = ["dmarc", "mtaSts", "dkim", "defaultQuotaMB"];

/** /mail/domains/new: a domain that receives mail, with the records it needs. */
function NewDomain() {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const kind = useKind(kinds.domain);
  const search = useSearch({ strict: false }) as { account?: unknown };
  const [account, setAccount] = useState(typeof search.account === "string" ? search.account : "");
  const accounts = useAccounts();
  const list = accounts.data ?? [];
  // A domain goes to the only account there is without asking.
  const owner = account || (list.length === 1 ? (list[0]?.id ?? "") : "");
  // Someone who may not list the accounts has none to give a domain either.
  const noAccount =
    (accounts.isSuccess && list.length === 0) || (accounts.isError && isForbidden(accounts.error));
  const [name, setName] = useState("");
  const [dns, setDNS] = useState<"auto" | "manual">("auto");
  const [catchAll, setCatchAll] = useState("");
  const [policy, setPolicy] = useState<Policy>("none");
  const [sts, setSTS] = useState<STSMode>("testing");
  const [algorithm, setAlgorithm] = useState<"rsa" | "ed25519">("rsa");
  const [quota, setQuota] = useState("");
  const [reportsTo, setReportsTo] = useState<string[]>([]);
  const flow = useMailFlow({
    onApplied: (cs) => {
      const id = cs.changes?.find((c) => c.kind === kinds.domain)?.id;
      void navigate({ to: id ? `/mail/domains/${id}` : "/mail" });
    },
  });
  const p = flow.problems;
  const [advanced, setAdvanced] = useAdvanced(p, advancedFields);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!kind || !owner) {
      return;
    }
    const spec: DomainSpec = {
      name: name.trim().toLowerCase().replace(/\.$/, ""),
      dns,
      ...(catchAll.trim() ? { catchAll: catchAll.trim().toLowerCase() } : {}),
      dkim: { algorithm },
      dmarc: { policy, ...(lines(reportsTo).length > 0 ? { reportsTo: lines(reportsTo) } : {}) },
      mtaSts: { mode: sts },
      ...(numberOrUndefined(quota) !== undefined
        ? { defaultQuotaMB: numberOrUndefined(quota) }
        : {}),
    };
    void flow.preview(intl.formatMessage(t("mail.newDomain.review"), { name: spec.name }), {
      send: (options) =>
        createResource(api, kind, { spec, scope: { level: "account", id: owner } }, options),
    });
  };
  return (
    <MailPage
      title={intl.formatMessage(t("mail.newDomain.title"))}
      description={intl.formatMessage(t("mail.newDomain.description"))}
      back={{ to: "/mail", label: intl.formatMessage(t("mail.common.backToMail")) }}
    >
      {noAccount ? (
        <NoAccountYet
          icon={AtSign}
          title={intl.formatMessage(t("mail.newDomain.noAccount"))}
          help={intl.formatMessage(t("mail.newDomain.noAccountHelp"))}
          ask={intl.formatMessage(t("mail.newDomain.noAccountAsk"))}
          open={intl.formatMessage(t("mail.newDomain.openAccount"))}
        />
      ) : (
        <Form onSubmit={submit} problems={p} className="flex flex-col gap-6">
          <Section title={intl.formatMessage(t("mail.newDomain.basics"))}>
            <AccountField value={owner} onChange={setAccount} error={p.scope} />
            <TextField
              label={intl.formatMessage(t("mail.newDomain.name"))}
              description={intl.formatMessage(t("mail.newDomain.nameHelp"))}
              value={name}
              onChange={setName}
              error={p.name}
              required
              placeholder={intl.formatMessage(t("mail.placeholder.domain"))}
              className="max-w-md"
            />
            <ChoiceField
              name="mail-dns"
              label={intl.formatMessage(t("mail.newDomain.dns"))}
              value={dns}
              onChange={setDNS}
              options={[
                {
                  value: "auto",
                  label: intl.formatMessage(t("mail.newDomain.dnsAuto")),
                  description: intl.formatMessage(t("mail.newDomain.dnsAutoHelp")),
                },
                {
                  value: "manual",
                  label: intl.formatMessage(t("mail.newDomain.dnsManual")),
                  description: intl.formatMessage(t("mail.newDomain.dnsManualHelp")),
                },
              ]}
            />
            <TextField
              label={intl.formatMessage(t("mail.newDomain.catchAll"))}
              description={intl.formatMessage(t("mail.newDomain.catchAllHelp"))}
              value={catchAll}
              onChange={setCatchAll}
              error={p.catchAll}
              inputMode="email"
              placeholder={intl.formatMessage(t("mail.placeholder.address"))}
              className="max-w-md"
            />
          </Section>
          <Collapsible open={advanced} onOpenChange={setAdvanced}>
            <CollapsibleTrigger>{intl.formatMessage(t("mail.form.advanced"))}</CollapsibleTrigger>
            <CollapsibleContent className="mt-4">
              <Section title={intl.formatMessage(t("mail.newDomain.security"))}>
                <div className="grid gap-4 sm:grid-cols-2">
                  <Field
                    label={intl.formatMessage(t("mail.newDomain.dmarc"))}
                    description={intl.formatMessage(t("mail.newDomain.dmarcHelp"))}
                    error={problemAt(p, "dmarc.policy")}
                  >
                    {(control) => (
                      <Select value={policy} onValueChange={(v) => setPolicy(v as Policy)}>
                        <SelectTrigger {...control}>
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          {(["none", "quarantine", "reject"] as const).map((v) => (
                            <SelectItem key={v} value={v}>
                              {intl.formatMessage(t("mail.domain.dmarcPolicy"), { policy: v })}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    )}
                  </Field>
                  <Field
                    label={intl.formatMessage(t("mail.newDomain.mtaSts"))}
                    description={intl.formatMessage(t("mail.newDomain.mtaStsHelp"))}
                    error={problemAt(p, "mtaSts")}
                  >
                    {(control) => (
                      <Select value={sts} onValueChange={(v) => setSTS(v as STSMode)}>
                        <SelectTrigger {...control}>
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          {(["testing", "enforce", "off"] as const).map((v) => (
                            <SelectItem key={v} value={v}>
                              {intl.formatMessage(t("mail.domain.stsMode"), { mode: v })}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    )}
                  </Field>
                  <Field
                    label={intl.formatMessage(t("mail.newDomain.dkim"))}
                    description={intl.formatMessage(t("mail.newDomain.dkimHelp"))}
                    error={problemAt(p, "dkim")}
                  >
                    {(control) => (
                      <Select
                        value={algorithm}
                        onValueChange={(v) => setAlgorithm(v as "rsa" | "ed25519")}
                      >
                        <SelectTrigger {...control}>
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          {(["rsa", "ed25519"] as const).map((v) => (
                            <SelectItem key={v} value={v}>
                              {intl.formatMessage(t("mail.domain.dkimAlgorithm"), { algorithm: v })}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    )}
                  </Field>
                  <TextField
                    label={intl.formatMessage(t("mail.newDomain.quota"))}
                    description={intl.formatMessage(t("mail.newDomain.quotaHelp"))}
                    value={quota}
                    onChange={setQuota}
                    error={problemAt(p, "defaultQuotaMB")}
                    inputMode="numeric"
                  />
                </div>
                <ListField
                  label={intl.formatMessage(t("mail.newDomain.reportsTo"))}
                  description={intl.formatMessage(t("mail.newDomain.reportsToHelp"))}
                  values={reportsTo}
                  onChange={setReportsTo}
                  error={problemAt(p, "dmarc.reportsTo")}
                  placeholder={intl.formatMessage(t("mail.placeholder.reportsAddress"))}
                  addLabel={intl.formatMessage(t("mail.form.addAddress"))}
                  itemLabel={(n) => intl.formatMessage(t("mail.form.address"), { n })}
                  max={5}
                />
              </Section>
            </CollapsibleContent>
          </Collapsible>
          <div className="flex flex-wrap gap-2">
            <Button type="submit" busy={flow.busy} disabled={!kind}>
              {intl.formatMessage(t("mail.form.review"))}
            </Button>
            <Button type="button" variant="outline" onClick={() => void navigate({ to: "/mail" })}>
              {intl.formatMessage(t("mail.form.cancel"))}
            </Button>
          </div>
        </Form>
      )}
      {flow.dialog}
    </MailPage>
  );
}

export default withMessages(NewDomain);
