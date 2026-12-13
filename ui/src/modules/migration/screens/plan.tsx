import { type FormEvent, useId, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { type Resource, useKinds } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Checkbox } from "@/design/components/ui/choice";
import { Alert, Badge } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { EmptyState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useFormat } from "@/lib/format";
import { type AccountChoice, list, type Migration, type Selection } from "../api";
import { m } from "../m";
import { useItemWords, useModuleTitle, useWarningText } from "../shared";
import type { PanelProps } from "./panels";

const severityTone = { blocking: "danger", warning: "warning", info: "info" } as const;

const outcomeWords = {
  native: m("migration.htaccess.native"),
  ignored: m("migration.htaccess.ignored"),
  setting: m("migration.htaccess.setting"),
  apache: m("migration.htaccess.apache"),
} as const;

/** The value of a select that keeps the source's choice: the server, or a copy of the plan. */
const keep = "-";

/** The names of the source's domains, as its sites, mail domains and zones have them. */
function sourceDomains(mig: Migration): string[] {
  const out = new Set<string>();
  for (const a of list(mig.status?.inventory?.accounts)) {
    for (const it of list(a.items)) {
      const name = it.site?.domain ?? it.mailDomain?.domain ?? it.dnsZone?.name;
      if (name) {
        out.add(name.toLowerCase());
      }
    }
  }
  return [...out].sort();
}

function resourceName(r: Resource): string {
  const spec = r.spec as { name?: string } | undefined;
  return spec?.name ?? r.id;
}

/** What comes over, where it goes and what to know first. */
export function PlanPanel({ mig, kind, change, editable }: PanelProps) {
  const intl = useIntl();
  const format = useFormat();
  const ids = useId();
  const warningText = useWarningText();
  const itemWords = useItemWords();
  const moduleTitle = useModuleTitle();
  const kinds = useKinds();
  const planKind = kinds.data?.find((k) => k.name === "hosting.plan");
  const resellerKind = kinds.data?.find((k) => k.name === "hosting.reseller");
  const plansHere = useResourceList(planKind);
  const resellers = useResourceList(resellerKind);
  const plan = mig.status?.plan;
  const selection: Selection = mig.spec.selection ?? {};
  const initial = useMemo(() => {
    const out: Record<string, AccountChoice> = {};
    for (const a of list(plan?.accounts)) {
      out[a.source] = {
        source: a.source,
        ...(a.slug ? { slug: a.slug } : {}),
        ...(a.skip ? { skip: true } : {}),
      };
    }
    return out;
  }, [plan]);
  const [choices, setChoices] = useState<Record<string, AccountChoice>>({});
  const [skipped, setSkipped] = useState<Set<string> | null>(null);
  const [domains, setDomains] = useState<Record<string, string> | null>(null);
  const [reseller, setReseller] = useState<string | null>(null);
  const [plans, setPlans] = useState<Record<string, string> | null>(null);
  if (!plan) {
    return <EmptyState className="mt-4" title={intl.formatMessage(m("migration.plan.empty"))} />;
  }
  const merged = { ...initial, ...choices };
  const skip = skipped ?? new Set(list(selection.skip));
  const renames = domains ?? { ...(selection.domains ?? {}) };
  const chosenReseller = reseller ?? selection.reseller ?? "";
  const planChoices = plans ?? { ...(selection.plans ?? {}) };
  const dirty =
    Object.keys(choices).length > 0 ||
    skipped !== null ||
    domains !== null ||
    reseller !== null ||
    plans !== null;
  const reset = () => {
    setChoices({});
    setSkipped(null);
    setDomains(null);
    setReseller(null);
    setPlans(null);
  };
  const save = (event: FormEvent) => {
    event.preventDefault();
    const accounts = Object.values(merged).map((c) => ({
      source: c.source,
      ...(c.slug ? { slug: c.slug } : {}),
      ...(c.skip ? { skip: true } : {}),
    }));
    const renamed = Object.fromEntries(
      Object.entries(renames)
        .map(([from, to]) => [from, to.trim().toLowerCase()] as const)
        .filter(([from, to]) => to !== "" && to !== from),
    );
    const next: Selection = {
      accounts,
      ...(skip.size > 0 ? { skip: [...skip].sort() } : {}),
      ...(Object.keys(renamed).length > 0 ? { domains: renamed } : {}),
      ...(chosenReseller ? { reseller: chosenReseller } : {}),
      ...(Object.keys(planChoices).length > 0 ? { plans: planChoices } : {}),
    };
    change.update(
      { title: intl.formatMessage(m("migration.plan.saveChange")), onApplied: reset },
      kind,
      mig,
      { ...mig.spec, selection: next },
    );
  };
  const inventory = mig.status?.inventory;
  const sourcePlans = list(inventory?.items).filter((it) => it.type === "plan");
  // The source's own items, such as a home server's shares, apps and
  // virtual machines, beside its accounts.
  const serverItems = list(inventory?.items).filter((it) => it.type !== "plan");
  const names = sourceDomains(mig);
  const htaccess = Object.entries(mig.status?.htaccess ?? {});
  // A home server's plan has only the server's own items, and no accounts
  // to list: what comes over says its size instead.
  const withAccounts = list(plan.accounts).length > 0 || serverItems.length === 0;
  const size = plan.sizeBytes ? (
    <p className="text-muted-foreground text-sm">
      {intl.formatMessage(m("migration.plan.size"), { size: format.bytes(plan.sizeBytes) })}
    </p>
  ) : null;
  const setSkip = (key: string, comes: boolean) => {
    const next = new Set(skip);
    if (comes) {
      next.delete(key);
    } else {
      next.add(key);
    }
    setSkipped(next);
  };
  return (
    <div className="mt-4 flex flex-col gap-6">
      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m("migration.plan.warnings"))}</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          {list(plan.warnings).length === 0 ? (
            <p className="text-muted-foreground">
              {intl.formatMessage(m("migration.plan.noWarnings"))}
            </p>
          ) : (
            list(plan.warnings).map((w) => (
              <Alert
                key={`${w.code} ${w.item ?? ""} ${w.account ?? ""} ${w.message}`}
                tone={severityTone[w.severity] ?? "info"}
              >
                {warningText(w)}
              </Alert>
            ))
          )}
        </CardContent>
      </Card>
      <Form onSubmit={save} className="flex flex-col gap-6">
        {withAccounts ? (
          <Card>
            <CardHeader>
              <CardTitle>{intl.formatMessage(m("migration.plan.accounts"))}</CardTitle>
            </CardHeader>
            <CardContent className="flex flex-col gap-4">
              {size}
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>{intl.formatMessage(m("migration.plan.column.comes"))}</TableHead>
                    <TableHead>{intl.formatMessage(m("migration.plan.column.source"))}</TableHead>
                    <TableHead>{intl.formatMessage(m("migration.plan.column.slug"))}</TableHead>
                    <TableHead>{intl.formatMessage(m("migration.plan.column.owner"))}</TableHead>
                    <TableHead>{intl.formatMessage(m("migration.plan.column.items"))}</TableHead>
                    <TableHead>{intl.formatMessage(m("migration.plan.column.size"))}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {list(plan.accounts).map((a) => {
                    const choice = merged[a.source] ?? { source: a.source };
                    const set = (next: Partial<AccountChoice>) =>
                      setChoices((c) => ({ ...c, [a.source]: { ...choice, ...next } }));
                    return (
                      <TableRow key={a.source}>
                        <TableCell>
                          <Checkbox
                            checked={!choice.skip}
                            disabled={!editable || Boolean(a.account)}
                            aria-label={intl.formatMessage(m("migration.plan.comesOver"), {
                              account: a.source,
                            })}
                            onCheckedChange={(v) => set({ skip: v !== true })}
                          />
                        </TableCell>
                        <TableCell className="font-medium">{a.source}</TableCell>
                        <TableCell>
                          {a.account ? (
                            <Badge variant="success">
                              {intl.formatMessage(m("migration.plan.imported"))}
                            </Badge>
                          ) : (
                            <Input
                              value={choice.slug ?? a.slug ?? ""}
                              disabled={!editable || choice.skip === true}
                              aria-label={intl.formatMessage(m("migration.plan.nameHere"), {
                                account: a.source,
                              })}
                              onChange={(e) => set({ slug: e.target.value.toLowerCase() })}
                              className="max-w-48"
                            />
                          )}
                        </TableCell>
                        <TableCell className="text-muted-foreground text-sm">
                          {a.owner ?? ""}
                        </TableCell>
                        <TableCell>{intl.formatNumber(a.items)}</TableCell>
                        <TableCell>{a.sizeBytes ? format.bytes(a.sizeBytes) : ""}</TableCell>
                      </TableRow>
                    );
                  })}
                </TableBody>
              </Table>
            </CardContent>
          </Card>
        ) : null}
        {list(inventory?.accounts).length > 0 || serverItems.length > 0 ? (
          <Card>
            <CardHeader>
              <CardTitle>{intl.formatMessage(m("migration.plan.items"))}</CardTitle>
            </CardHeader>
            <CardContent className="flex flex-col gap-3">
              {withAccounts ? null : size}
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m("migration.plan.itemsDescription"))}
              </p>
              {serverItems.length > 0 ? (
                <details className="rounded-md border border-border p-3">
                  <summary className="cursor-pointer font-medium">
                    {intl.formatMessage(m("migration.plan.serverItemsOf"), {
                      count: serverItems.filter((it) => !skip.has(it.key)).length,
                      total: serverItems.length,
                    })}
                  </summary>
                  <ul className="mt-3 flex flex-col gap-2">
                    {serverItems.map((it) => (
                      <li key={it.key} className="flex items-center gap-2">
                        <Checkbox
                          id={`${ids}-${it.key}`}
                          checked={!skip.has(it.key)}
                          disabled={!editable}
                          onCheckedChange={(v) => setSkip(it.key, v === true)}
                        />
                        <Label htmlFor={`${ids}-${it.key}`} className="font-normal">
                          {it.title}{" "}
                          <span className="text-muted-foreground">{itemWords(it.type)}</span>
                        </Label>
                      </li>
                    ))}
                  </ul>
                </details>
              ) : null}
              {list(inventory?.accounts)
                .filter((a) => !merged[a.account.slug]?.skip)
                .map((a) => (
                  <details key={a.account.slug} className="rounded-md border border-border p-3">
                    <summary className="cursor-pointer font-medium">
                      {intl.formatMessage(m("migration.plan.itemsOf"), {
                        account: a.account.slug,
                        count: list(a.items).filter((it) => !skip.has(it.key)).length,
                        total: list(a.items).length,
                      })}
                    </summary>
                    <ul className="mt-3 flex flex-col gap-2">
                      {list(a.items).map((it) => (
                        <li key={it.key} className="flex items-center gap-2">
                          <Checkbox
                            id={`${ids}-${it.key}`}
                            checked={!skip.has(it.key)}
                            disabled={!editable}
                            onCheckedChange={(v) => setSkip(it.key, v === true)}
                          />
                          <Label htmlFor={`${ids}-${it.key}`} className="font-normal">
                            {it.title}{" "}
                            <span className="text-muted-foreground">{itemWords(it.type)}</span>
                          </Label>
                        </li>
                      ))}
                    </ul>
                  </details>
                ))}
            </CardContent>
          </Card>
        ) : null}
        {names.length > 0 ? (
          <Card>
            <CardHeader>
              <CardTitle>{intl.formatMessage(m("migration.plan.domains"))}</CardTitle>
            </CardHeader>
            <CardContent className="flex flex-col gap-3">
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m("migration.plan.domainsDescription"))}
              </p>
              <div className="grid gap-x-4 gap-y-2 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)]">
                {names.map((d) => (
                  <div key={d} className="contents">
                    <Label htmlFor={`${ids}-domain-${d}`} className="self-center font-mono text-sm">
                      {d}
                    </Label>
                    <Input
                      id={`${ids}-domain-${d}`}
                      value={renames[d] ?? ""}
                      placeholder={d}
                      disabled={!editable}
                      onChange={(e) => setDomains({ ...renames, [d]: e.target.value })}
                    />
                  </div>
                ))}
              </div>
            </CardContent>
          </Card>
        ) : null}
        {planKind || resellerKind ? (
          <Card>
            <CardHeader>
              <CardTitle>{intl.formatMessage(m("migration.plan.where"))}</CardTitle>
            </CardHeader>
            <CardContent className="flex flex-col gap-4">
              {resellerKind ? (
                <Field label={intl.formatMessage(m("migration.plan.reseller"))}>
                  <Select
                    value={chosenReseller || keep}
                    disabled={!editable}
                    onValueChange={(v) => setReseller(v === keep ? "" : v)}
                  >
                    <SelectTrigger className="max-w-80">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value={keep}>
                        {intl.formatMessage(m("migration.plan.resellerNone"))}
                      </SelectItem>
                      {list(resellers.data?.items).map((r) => (
                        <SelectItem key={r.id} value={r.id}>
                          {resourceName(r)}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </Field>
              ) : null}
              {planKind
                ? sourcePlans.map((p) => (
                    <Field
                      key={p.key}
                      label={intl.formatMessage(m("migration.plan.planOf"), { plan: p.title })}
                    >
                      <Select
                        value={planChoices[p.key] ?? keep}
                        disabled={!editable}
                        onValueChange={(v) => {
                          const next = { ...planChoices };
                          if (v === keep) {
                            delete next[p.key];
                          } else {
                            next[p.key] = v;
                          }
                          setPlans(next);
                        }}
                      >
                        <SelectTrigger className="max-w-80">
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value={keep}>
                            {intl.formatMessage(m("migration.plan.planCopy"))}
                          </SelectItem>
                          {list(plansHere.data?.items).map((r) => (
                            <SelectItem key={r.id} value={r.id}>
                              {resourceName(r)}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </Field>
                  ))
                : null}
            </CardContent>
          </Card>
        ) : null}
        {editable ? (
          <div className="flex flex-wrap gap-2">
            <Button type="submit" variant="outline" disabled={!dirty || change.busy}>
              {intl.formatMessage(m("migration.plan.save"))}
            </Button>
            {dirty ? (
              <Button type="button" variant="ghost" onClick={reset}>
                {intl.formatMessage(m("migration.plan.reset"))}
              </Button>
            ) : null}
          </div>
        ) : null}
      </Form>
      {list(plan.modules).length > 0 ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("migration.plan.modules"))}</CardTitle>
          </CardHeader>
          <CardContent>
            <ul className="flex flex-col gap-2">
              {list(plan.modules).map((mod) => (
                <li key={mod.id} className="flex flex-wrap items-center gap-2">
                  <span className="font-medium">{moduleTitle(mod.id)}</span>
                  <Badge variant={mod.on ? "success" : "warning"}>
                    {intl.formatMessage(
                      mod.on ? m("migration.plan.moduleOn") : m("migration.plan.moduleOff"),
                    )}
                  </Badge>
                  <span className="text-muted-foreground text-sm">
                    {intl.formatList(list(mod.types).map(itemWords))}
                  </span>
                </li>
              ))}
            </ul>
          </CardContent>
        </Card>
      ) : null}
      {htaccess.map(([key, result]) => (
        <Card key={key}>
          <CardHeader>
            <CardTitle>
              {intl.formatMessage(m("migration.plan.htaccess"), {
                site: key.replace(/^site:/, ""),
              })}
            </CardTitle>
          </CardHeader>
          <CardContent>
            <Table>
              <TableBody>
                {list(result.lines).map((l) => (
                  <TableRow key={`${l.file}:${l.line}`}>
                    <TableCell className="text-muted-foreground text-sm">{`${l.file}:${l.line}`}</TableCell>
                    <TableCell>
                      <code className="break-all font-mono text-sm">{l.text}</code>
                    </TableCell>
                    <TableCell>
                      <Badge variant={l.outcome === "apache" ? "warning" : "neutral"}>
                        {intl.formatMessage(outcomeWords[l.outcome])}
                      </Badge>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      ))}
    </div>
  );
}
