import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { type FormEvent, type ReactNode, useState } from "react";
import { useIntl } from "react-intl";
import { createResource, updateResource } from "@/app/screens/resources/api";
import { type Kind, resourceTitle } from "@/app/screens/resources/kinds";
import { isForbidden, useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent } from "@/design/components/ui/card";
import { Checkbox, RadioGroup, RadioGroupItem, Switch } from "@/design/components/ui/choice";
import { Alert } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input, Textarea } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { joinDetails } from "@/design/words";
import { useApi } from "@/lib/api/context";
import {
  base,
  type Frequency,
  kindNames,
  list,
  type Policy,
  type PolicySpec,
  type PolicyStatus,
  type Retention,
  useDestinations,
  useKind,
  useOne,
} from "./api";
import { m } from "./ids";
import {
  BackupsScreen,
  frequencyMessages,
  Gate,
  PathText,
  ScreenHeader,
  typeMessages,
  useBackupsChange,
} from "./parts";

const frequencies: readonly Frequency[] = ["hourly", "daily", "weekly"];

/** What each frequency keeps unless someone says otherwise, as the panel's defaults do. */
const defaultKeep: Record<Frequency, Retention> = {
  hourly: { hourly: 24, daily: 7, weekly: 4, monthly: 6 },
  daily: { daily: 7, weekly: 4, monthly: 6 },
  weekly: { weekly: 8, monthly: 12 },
};

const periods = ["hourly", "daily", "weekly", "monthly", "yearly", "last"] as const;

type Taken = "all" | "plans" | "some" | "none";

const takenMessages = {
  all: m("backups.policyForm.allAccounts"),
  plans: m("backups.policyForm.planAccounts"),
  some: m("backups.policyForm.someAccounts"),
  none: m("backups.policyForm.noAccounts"),
};

/** Lines of a text area, trimmed, without the empty ones. */
const lines = (text: string) =>
  text
    .split("\n")
    .map((l) => l.trim())
    .filter(Boolean);

/** A group of a form's fields, with its heading. */
function Group({ title, children }: { title: string; children: ReactNode }) {
  return (
    <fieldset className="flex flex-col gap-3">
      <legend className="mb-1 font-semibold">{title}</legend>
      {children}
    </fieldset>
  );
}

/** Checkboxes for the resources of a kind, ticked as chosen says. */
function Choices({
  name,
  kind,
  chosen,
  onChange,
  failed,
}: {
  name: string;
  kind: Kind | undefined;
  chosen: Set<string>;
  onChange: (next: Set<string>) => void;
  failed: string;
}) {
  const items = useResourceList(kind);
  if (items.isError && !isForbidden(items.error)) {
    return <ErrorState title={failed} error={items.error} onRetry={() => void items.refetch()} />;
  }
  return (
    <ul className="ms-7 grid max-h-64 gap-2 overflow-y-auto sm:grid-cols-2">
      {list(items.data?.items)
        .filter((r) => !r.deletedAt)
        .map((r) => (
          <li key={r.id} className="flex items-center gap-2">
            <Checkbox
              id={`policy-${name}-${r.id}`}
              checked={chosen.has(r.id)}
              onCheckedChange={(on) => {
                const next = new Set(chosen);
                if (on === true) next.add(r.id);
                else next.delete(r.id);
                onChange(next);
              }}
            />
            <Label htmlFor={`policy-${name}-${r.id}`} className="font-normal">
              {resourceTitle(kind, r)}
            </Label>
          </li>
        ))}
    </ul>
  );
}

/** Creates a policy, or changes one. */
function PolicyForm({ policy }: { policy?: Policy }) {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const change = useBackupsChange();
  const kind = useKind(kindNames.policy).kind;
  const accountKind = useKind("core.account").kind;
  // Plans are the hosting module's, and a policy takes the accounts on
  // them only while hosting is on.
  const planKind = useKind("hosting.plan").kind;
  const destinations = useDestinations();
  const spec = policy?.spec;
  const target = spec?.target;
  const [name, setName] = useState(spec?.name ?? "");
  const [description, setDescription] = useState(spec?.description ?? "");
  const [server, setServer] = useState(target?.server ?? false);
  const [taken, setTaken] = useState<Taken>(
    target?.allAccounts
      ? "all"
      : list(target?.plans).length > 0
        ? "plans"
        : list(target?.accounts).length > 0
          ? "some"
          : spec
            ? "none"
            : "all",
  );
  const [chosen, setChosen] = useState<Set<string>>(new Set(list(target?.accounts)));
  const [chosenPlans, setChosenPlans] = useState<Set<string>>(new Set(list(target?.plans)));
  const takenChoices: readonly Taken[] =
    planKind || list(target?.plans).length > 0
      ? ["all", "plans", "some", "none"]
      : ["all", "some", "none"];
  const [paths, setPaths] = useState(list(target?.paths).join("\n"));
  const [exclude, setExclude] = useState(list(target?.exclude).join("\n"));
  const [frequency, setFrequency] = useState<Frequency>(spec?.frequency ?? "daily");
  const [keep, setKeep] = useState<Retention>(spec?.keep ?? defaultKeep.daily);
  const [touchedKeep, setTouchedKeep] = useState(spec !== undefined);
  const [followPlans, setFollowPlans] = useState(spec?.followPlans ?? false);
  const [where, setWhere] = useState<Set<string>>(new Set(list(spec?.destinations)));
  const ready = destinations.items.filter((d) => d.status?.phase === "ready");
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!kind) {
      return;
    }
    const next: PolicySpec = {
      name: name.trim(),
      target: {
        ...(server ? { server: true } : {}),
        ...(taken === "all" ? { allAccounts: true } : {}),
        ...(taken === "plans" ? { plans: [...chosenPlans] } : {}),
        ...(taken === "some" ? { accounts: [...chosen] } : {}),
        ...(lines(paths).length > 0 ? { paths: lines(paths) } : {}),
        ...(lines(exclude).length > 0 ? { exclude: lines(exclude) } : {}),
        ...(list(target?.resources).length > 0 ? { resources: list(target?.resources) } : {}),
      },
      frequency,
      keep,
      destinations: [...where],
      ...(followPlans ? { followPlans: true } : {}),
      ...(spec?.paused ? { paused: true } : {}),
      ...(description.trim() ? { description: description.trim() } : {}),
    };
    change.launch({
      title: intl.formatMessage(
        policy ? m("backups.policyForm.changeTitle") : m("backups.policyForm.createTitle"),
        {
          name: next.name,
        },
      ),
      send: (options) =>
        policy
          ? updateResource(
              api,
              kind,
              policy.id,
              { spec: next, revision: policy.resource.revision },
              options,
            )
          : createResource(api, kind, { spec: next, scope: { level: "server" } }, options),
      onApplied: (applied) => {
        const id = policy?.id ?? applied.changes?.[0]?.id;
        void navigate({ to: id ? `${base}/policies/${id}` : `${base}/policies` });
      },
    });
  };
  return (
    <Form className="flex flex-col gap-6" onSubmit={submit}>
      {ready.length === 0 && !destinations.error && !destinations.pending ? (
        <Alert
          tone="warning"
          title={intl.formatMessage(m("backups.policyForm.noDestinations"))}
          actions={
            <Button asChild size="sm" variant="outline">
              <Link to={`${base}/destinations/new`}>
                {intl.formatMessage(m("backups.setup.destination"))}
              </Link>
            </Button>
          }
        >
          {intl.formatMessage(m("backups.policyForm.noDestinationsHelp"))}
        </Alert>
      ) : null}
      <Card>
        <CardContent className="flex flex-col gap-6">
          <Field
            label={intl.formatMessage(m("backups.policyForm.name"))}
            description={intl.formatMessage(m("backups.form.nameHelp"))}
          >
            <Input
              value={name}
              required
              readOnly={policy !== undefined}
              pattern="[a-z][a-z0-9\-]{0,39}"
              placeholder={intl.formatMessage(m("backups.policyForm.namePlaceholder"))}
              onChange={(e) => setName(e.target.value.toLowerCase())}
            />
          </Field>
          <Group title={intl.formatMessage(m("backups.policyForm.what"))}>
            <div className="flex items-start gap-3">
              <Checkbox
                id="policy-server"
                checked={server}
                onCheckedChange={(on) => setServer(on === true)}
              />
              <Label htmlFor="policy-server" className="flex flex-col items-start gap-0.5">
                <span>{intl.formatMessage(m("backups.target.server"))}</span>
                <span className="font-normal text-muted-foreground text-xs">
                  {intl.formatMessage(m("backups.policyForm.serverHelp"))}
                </span>
              </Label>
            </div>
            <RadioGroup
              value={taken}
              onValueChange={(v) => setTaken(v as Taken)}
              aria-label={intl.formatMessage(m("backups.policyForm.accounts"))}
            >
              {takenChoices.map((t) => (
                <div key={t} className="flex items-center gap-3">
                  <RadioGroupItem id={`policy-accounts-${t}`} value={t} />
                  <Label htmlFor={`policy-accounts-${t}`}>
                    {intl.formatMessage(takenMessages[t])}
                  </Label>
                </div>
              ))}
            </RadioGroup>
            {taken === "plans" ? (
              <Choices
                name="plan"
                kind={planKind}
                chosen={chosenPlans}
                onChange={setChosenPlans}
                failed={intl.formatMessage(m("backups.policyForm.plansFailed"))}
              />
            ) : taken === "some" ? (
              <Choices
                name="account"
                kind={accountKind}
                chosen={chosen}
                onChange={setChosen}
                failed={intl.formatMessage(m("backups.policyForm.accountsFailed"))}
              />
            ) : null}
            <Field
              label={intl.formatMessage(m("backups.policyForm.paths"))}
              description={intl.formatMessage(m("backups.policyForm.pathsHelp"))}
            >
              <Textarea
                rows={2}
                className="font-mono"
                value={paths}
                placeholder="/mnt/racksail/tank/media"
                translate="no"
                onChange={(e) => setPaths(e.target.value)}
              />
            </Field>
            <Field
              label={intl.formatMessage(m("backups.policyForm.exclude"))}
              description={intl.formatMessage(m("backups.policyForm.excludeHelp"))}
            >
              <Textarea
                rows={2}
                className="font-mono"
                value={exclude}
                placeholder="*.tmp"
                translate="no"
                onChange={(e) => setExclude(e.target.value)}
              />
            </Field>
          </Group>
          <Group title={intl.formatMessage(m("backups.policyForm.when"))}>
            <RadioGroup
              value={frequency}
              onValueChange={(v) => {
                const f = v as Frequency;
                setFrequency(f);
                if (!touchedKeep) {
                  setKeep(defaultKeep[f]);
                }
              }}
              aria-label={intl.formatMessage(m("backups.col.often"))}
              className="sm:grid-cols-3"
            >
              {frequencies.map((f) => (
                <div key={f} className="flex items-center gap-3">
                  <RadioGroupItem id={`policy-frequency-${f}`} value={f} />
                  <Label htmlFor={`policy-frequency-${f}`}>
                    {intl.formatMessage(frequencyMessages[f])}
                  </Label>
                </div>
              ))}
            </RadioGroup>
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("backups.policyForm.window"))}
            </p>
            <div className="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-6">
              {periods.map((p) => (
                <Field key={p} label={intl.formatMessage(m(`backups.policyForm.keep.${p}`))}>
                  <Input
                    type="number"
                    min={0}
                    max={p === "yearly" ? 100 : 1000}
                    value={keep[p] ?? 0}
                    onChange={(e) => {
                      setTouchedKeep(true);
                      const n = Math.max(0, Number.parseInt(e.target.value, 10) || 0);
                      setKeep((prev) => ({ ...prev, [p]: n }));
                    }}
                  />
                </Field>
              ))}
            </div>
            <div className="flex items-start gap-3">
              <Switch id="policy-plans" checked={followPlans} onCheckedChange={setFollowPlans} />
              <Label htmlFor="policy-plans" className="flex flex-col items-start gap-0.5">
                <span>{intl.formatMessage(m("backups.policyForm.followPlans"))}</span>
                <span className="font-normal text-muted-foreground text-xs">
                  {intl.formatMessage(m("backups.policyForm.followPlansHelp"))}
                </span>
              </Label>
            </div>
          </Group>
          <Group title={intl.formatMessage(m("backups.policyForm.where"))}>
            {destinations.error ? (
              <ErrorState
                title={intl.formatMessage(m("backups.destinations.failed"))}
                error={destinations.error}
                onRetry={() => void destinations.refetch()}
              />
            ) : destinations.pending ? (
              <Skeleton className="h-16 w-full" />
            ) : destinations.items.length === 0 ? (
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m("backups.policyForm.noDestinations"))}
              </p>
            ) : (
              <ul className="grid gap-2 sm:grid-cols-2">
                {destinations.items.map((d) => (
                  <li key={d.id} className="flex items-start gap-2">
                    <Checkbox
                      id={`policy-dest-${d.id}`}
                      checked={where.has(d.id)}
                      onCheckedChange={(on) =>
                        setWhere((prev) => {
                          const next = new Set(prev);
                          if (on === true) next.add(d.id);
                          else next.delete(d.id);
                          return next;
                        })
                      }
                    />
                    <Label
                      htmlFor={`policy-dest-${d.id}`}
                      className="flex flex-col items-start gap-0.5"
                    >
                      <span>{d.spec.name}</span>
                      <span className="font-normal text-muted-foreground text-xs">
                        {joinDetails(intl, [
                          intl.formatMessage(typeMessages[d.spec.type]),
                          d.status?.location ? (
                            <PathText key="location" path={d.status.location} className="text-xs" />
                          ) : null,
                        ])}
                      </span>
                    </Label>
                  </li>
                ))}
              </ul>
            )}
          </Group>
          <Field label={intl.formatMessage(m("backups.form.description"))}>
            <Input
              value={description}
              maxLength={200}
              onChange={(e) => setDescription(e.target.value)}
            />
          </Field>
        </CardContent>
      </Card>
      <div className="flex flex-wrap justify-end gap-2">
        <Button asChild variant="outline">
          <Link
            activeOptions={{ exact: true }}
            to={policy ? `${base}/policies/${policy.id}` : `${base}/policies`}
          >
            {intl.formatMessage(m("backups.form.cancel"))}
          </Link>
        </Button>
        <Button type="submit" disabled={!kind || name.trim() === "" || where.size === 0}>
          {intl.formatMessage(m("backups.form.preview"))}
        </Button>
      </div>
      {change.dialog}
    </Form>
  );
}

function NewPolicyScreen() {
  const intl = useIntl();
  return (
    <div className="mx-auto flex max-w-4xl flex-col gap-6">
      <ScreenHeader
        title={intl.formatMessage(m("backups.policyForm.newTitle"))}
        description={intl.formatMessage(m("backups.policyForm.newDescription"))}
        back={{ to: `${base}/policies`, label: intl.formatMessage(m("backups.policies.title")) }}
      />
      <PolicyForm />
    </div>
  );
}

function EditPolicyScreen() {
  const intl = useIntl();
  const { id } = useParams({ strict: false }) as { id?: string };
  const policy = useOne<PolicySpec, PolicyStatus>(kindNames.policy, id);
  return (
    <Gate
      pending={policy.pending}
      error={policy.error}
      failed={intl.formatMessage(m("backups.policy.failed"))}
      onRetry={() => void policy.refetch()}
    >
      {policy.item ? (
        <div className="mx-auto flex max-w-4xl flex-col gap-6">
          <ScreenHeader
            title={intl.formatMessage(m("backups.policyForm.editTitle"), {
              name: policy.item.spec.name,
            })}
            back={{ to: `${base}/policies/${policy.item.id}`, label: policy.item.spec.name }}
          />
          <PolicyForm policy={policy.item} />
        </div>
      ) : null}
    </Gate>
  );
}

export function NewPolicy() {
  return (
    <BackupsScreen>
      <NewPolicyScreen />
    </BackupsScreen>
  );
}

export function EditPolicy() {
  return (
    <BackupsScreen>
      <EditPolicyScreen />
    </BackupsScreen>
  );
}
