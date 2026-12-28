import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { ArrowLeft, Check, Store } from "lucide-react";
import { type FormEvent, useId, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { NoAccountYet } from "@/app/identity/no-account";
import { listResources } from "@/app/screens/resources/api";
import { useKinds, valueAt } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Checkbox, RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { Alert } from "@/design/components/ui/display";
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
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { cn } from "@/lib/utils";
import {
  type Item,
  installAddon,
  installationOf,
  installItem,
  type Place,
  paths,
  type RecipeInput,
  recipeOf,
  servesAt,
  useAccounts,
  useItem,
} from "../api";
import { withMarketplaceMessages } from "../catalog";
import { m } from "../messages";
import {
  FitList,
  ItemIcon,
  LicenseLabel,
  PermissionsList,
  selector,
  TrustBadge,
  useChange,
} from "../parts";
import { blockerOf, useInstallPlaces } from "./item";

type Step = "where" | "settings" | "permissions" | "license" | "review";

/** An input's value as the recipe wants it, from what was typed or picked. */
export function typed(input: RecipeInput, value: unknown): unknown {
  if (input.type === "integer") {
    return value === "" || value === undefined ? undefined : Number(value);
  }
  if (input.type === "boolean") {
    return Boolean(value);
  }
  return value === "" ? undefined : value;
}

/** What is wrong with an input's value, or undefined, checked as the recipe engine checks it. */
export function problemOf(
  intl: ReturnType<typeof useIntl>,
  input: RecipeInput,
  value: unknown,
): string | undefined {
  const empty = value === undefined || value === "";
  if (input.required && empty && input.type !== "boolean") {
    return intl.formatMessage(m("marketplace.install.required"));
  }
  if (empty) {
    return undefined;
  }
  if (input.type === "integer") {
    const n = Number(value);
    if (
      !Number.isInteger(n) ||
      (input.min !== undefined && n < input.min) ||
      (input.max !== undefined && n > input.max)
    ) {
      return input.min !== undefined && input.max !== undefined
        ? intl.formatMessage(m("marketplace.install.between"), { min: input.min, max: input.max })
        : intl.formatMessage(m("marketplace.install.whole"));
    }
  }
  if (
    input.type === "domain" &&
    !/^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/i.test(
      String(value),
    )
  ) {
    return intl.formatMessage(m("marketplace.install.domain"));
  }
  if (input.type === "email" && !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(String(value))) {
    return intl.formatMessage(m("marketplace.install.email"));
  }
  if (input.pattern) {
    try {
      if (!new RegExp(`^(?:${input.pattern})$`).test(String(value))) {
        return intl.formatMessage(m("marketplace.install.pattern"));
      }
    } catch {
      // The recipe engine says what is wrong with a pattern it can't read.
    }
  }
  return undefined;
}

/** A resource of a kind in the account an item is installed into, for a resource input. */
function ResourcePicker({
  kindName,
  account,
  value,
  onChange,
}: {
  kindName: string | undefined;
  account: string;
  value: string;
  onChange: (value: string) => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const kinds = useKinds();
  const kind = kinds.data?.find((k) => k.name === kindName);
  const list = useQuery({
    queryKey: ["marketplace", "resource-input", kindName, account],
    queryFn: () =>
      listResources(api, kind as NonNullable<typeof kind>, {
        ...(account ? { scope: `account:${account}` } : {}),
        limit: 1000,
      }),
    enabled: kind !== undefined,
  });
  if (!kind) {
    return (
      <Input
        value={value}
        className="font-mono"
        spellCheck={false}
        onChange={(e) => onChange(e.target.value)}
      />
    );
  }
  const items = list.data?.items ?? [];
  return (
    <Select value={value} onValueChange={onChange}>
      <SelectTrigger>
        <SelectValue placeholder={intl.formatMessage(m("marketplace.install.pickResource"))} />
      </SelectTrigger>
      <SelectContent>
        {items.map((r) => {
          const title = kind.ui.titleField ? valueAt(r.spec, kind.ui.titleField) : undefined;
          return (
            <SelectItem key={r.id} value={r.id}>
              {typeof title === "string" && title ? title : r.id}
            </SelectItem>
          );
        })}
      </SelectContent>
    </Select>
  );
}

/** One of a recipe's inputs, as the control its type calls for. */
function RecipeField({
  input,
  note,
  value,
  error,
  account,
  onChange,
}: {
  input: RecipeInput;
  /** What this server makes of the input, which the recipe can't say. */
  note: string | undefined;
  value: unknown;
  error: string | undefined;
  account: string;
  onChange: (value: unknown) => void;
}) {
  const intl = useIntl();
  const id = useId();
  if (input.type === "boolean") {
    return (
      <div className="flex items-start gap-2">
        <Checkbox id={id} checked={Boolean(value)} onCheckedChange={(v) => onChange(v === true)} />
        <div className="flex flex-col gap-0.5">
          <Label htmlFor={id}>{input.label}</Label>
          {input.description ? (
            <p className="text-muted-foreground text-xs">{input.description}</p>
          ) : null}
        </div>
      </div>
    );
  }
  const text = typeof value === "number" ? String(value) : typeof value === "string" ? value : "";
  return (
    <Field
      label={input.label}
      required={input.required ?? false}
      requiredLabel={intl.formatMessage(m("marketplace.install.requiredMark"))}
      {...(input.description || note
        ? { description: [input.description, note].filter(Boolean).join(" ") }
        : {})}
      {...(error ? { error } : {})}
    >
      {input.type === "select" ? (
        <Select value={text} onValueChange={onChange}>
          <SelectTrigger>
            <SelectValue placeholder={intl.formatMessage(m("marketplace.install.pick"))} />
          </SelectTrigger>
          <SelectContent>
            {(input.options ?? []).map((o) => (
              <SelectItem key={o.value} value={o.value}>
                {o.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      ) : input.type === "resource" ? (
        <ResourcePicker kindName={input.kind} account={account} value={text} onChange={onChange} />
      ) : input.type === "text" ? (
        <Textarea value={text} onChange={(e) => onChange(e.target.value)} />
      ) : (
        <Input
          value={text}
          type={
            input.type === "password" || input.type === "secret"
              ? "password"
              : input.type === "integer"
                ? "number"
                : input.type === "email"
                  ? "email"
                  : "text"
          }
          {...(input.type === "integer" && input.min !== undefined ? { min: input.min } : {})}
          {...(input.type === "integer" && input.max !== undefined ? { max: input.max } : {})}
          autoComplete={
            input.type === "password" || input.type === "secret" ? "new-password" : "off"
          }
          spellCheck={false}
          onChange={(e) =>
            onChange(input.type === "domain" ? e.target.value.trim().toLowerCase() : e.target.value)
          }
        />
      )}
    </Field>
  );
}

/** The steps of installing an item, as a list of where the person is. */
function Steps({ steps, at }: { steps: readonly Step[]; at: number }) {
  const intl = useIntl();
  return (
    <ol
      className="flex flex-wrap gap-x-6 gap-y-2 text-sm"
      aria-label={intl.formatMessage(m("marketplace.install.steps"))}
    >
      {steps.map((s, i) => (
        <li
          key={s}
          aria-current={i === at ? "step" : undefined}
          className={cn(
            "flex items-center gap-2",
            i === at ? "font-semibold" : "text-muted-foreground",
          )}
        >
          <span
            className={cn(
              "flex size-6 items-center justify-center rounded-full border text-xs",
              i < at
                ? "border-primary bg-primary text-primary-foreground"
                : i === at
                  ? "border-primary"
                  : "border-border",
            )}
            aria-hidden="true"
          >
            {i < at ? <Check className="size-3" /> : i + 1}
          </span>
          {intl.formatMessage(m("marketplace.install.step"), { step: s })}
        </li>
      ))}
    </ol>
  );
}

/** The wizard's steps for an item: only those it needs, and the review last. */
export function stepsFor(item: Item, places: readonly Place[], accounts: number): Step[] {
  const steps: Step[] = [];
  if (places.length > 1 || (places[0] === "account" && accounts !== 1)) {
    steps.push("where");
  }
  if ((recipeOf(item).inputs ?? []).length > 0) {
    steps.push("settings");
  }
  if (item.kind === "addon") {
    steps.push("permissions");
  }
  if (item.notice) {
    steps.push("license");
  }
  steps.push("review");
  return steps;
}

/**
 * Installing an item, one step at a time and only the steps it needs:
 * where it goes, the values its recipe asks for, the permissions of an
 * add-on to approve and the license of software that isn't open source to
 * accept, then the preview of everything it installs, applied as one
 * change.
 */
function Install() {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const { catalog, item: id } = useParams({ strict: false }) as { catalog: string; item: string };
  const [chosenPlace, setChosenPlace] = useState<Place | undefined>(undefined);
  const first = useItem(catalog, id, chosenPlace);
  const item = first.data;
  const places = useInstallPlaces(item);
  const place: Place | undefined = chosenPlace ?? places[0];
  const accounts = useAccounts(places.includes("account"));
  const accountChoices = accounts.data ?? [];
  const [account, setAccount] = useState("");
  const chosenAccount =
    account || (accountChoices.length === 1 ? (accountChoices[0]?.id ?? "") : "");
  const [values, setValues] = useState<Record<string, unknown>>({});
  const [approved, setApproved] = useState(false);
  const [accepted, setAccepted] = useState(false);
  const [at, setAt] = useState(0);
  const [tried, setTried] = useState<Step | null>(null);
  const change = useChange({
    onApplied: (cs) => {
      const inst = installationOf(cs);
      void navigate({ to: inst ? paths.installation(inst) : paths.installed });
    },
  });
  const approveId = useId();
  const acceptId = useId();

  const inputs = useMemo(() => (item ? (recipeOf(item).inputs ?? []) : []), [item]);
  if (first.isPending) {
    return (
      <div className="mx-auto flex max-w-3xl flex-col gap-4" aria-busy="true">
        <Skeleton className="h-12 w-full" />
        <Skeleton className="h-64 w-full" />
      </div>
    );
  }
  if (first.isError || !item) {
    return (
      <ErrorState
        headingLevel={1}
        title={intl.formatMessage(m("marketplace.item.failed"))}
        error={first.error}
        onRetry={() => void first.refetch()}
      />
    );
  }
  const steps = stepsFor(item, places, accountChoices.length);
  const step = steps[Math.min(at, steps.length - 1)] ?? "review";
  const blocker = blockerOf(intl, item, places);
  const current = (input: RecipeInput) =>
    input.name in values
      ? values[input.name]
      : (input.default ?? (input.type === "boolean" ? false : ""));
  const problems = Object.fromEntries(
    inputs.map((input) => [input.name, problemOf(intl, input, current(input))]),
  );
  const placeProblem =
    place === "account" && !chosenAccount
      ? intl.formatMessage(m("marketplace.install.accountMissing"))
      : undefined;
  const stepProblem = (s: Step): boolean => {
    switch (s) {
      case "where":
        return !place || placeProblem !== undefined;
      case "settings":
        return Object.values(problems).some(Boolean);
      case "permissions":
        return !approved;
      case "license":
        return !accepted;
    }
    return false;
  };
  const secret = inputs.some((input) => input.type === "password" || input.type === "secret");
  const scope =
    place === "account"
      ? { level: "account" as const, id: chosenAccount }
      : { level: "server" as const };

  const review = () => {
    const given: Record<string, unknown> = {};
    for (const input of inputs) {
      const v = typed(input, current(input));
      if (v !== undefined) {
        given[input.name] = v;
      }
    }
    const license = item.notice ? { acceptLicense: accepted } : {};
    change.start(
      intl.formatMessage(m("marketplace.install.changeTitle"), {
        name: item.name,
        version: item.version,
      }),
      undefined,
      {
        carriesSecrets: secret,
        send: (options) =>
          item.kind === "addon"
            ? installAddon(
                api,
                {
                  catalog: item.catalog,
                  item: item.id,
                  scope,
                  approved: item.addon?.permissions ?? {},
                  ...license,
                },
                options,
              )
            : installItem(
                api,
                { catalog: item.catalog, item: item.id, scope, inputs: given, ...license },
                options,
              ),
      },
    );
  };

  const next = (e: FormEvent) => {
    e.preventDefault();
    if (stepProblem(step)) {
      setTried(step);
      return;
    }
    if (step === "review") {
      for (const [i, s] of steps.entries()) {
        if (stepProblem(s)) {
          setAt(i);
          setTried(s);
          return;
        }
      }
      review();
      return;
    }
    setTried(null);
    setAt(at + 1);
  };
  const show = tried === step;

  return (
    <Form className="mx-auto flex max-w-3xl flex-col gap-6" onSubmit={next}>
      <Button asChild variant="ghost" className="w-fit">
        <Link activeOptions={{ exact: true }} to={paths.item(item.catalog, item.id)}>
          <ArrowLeft className="rtl:rotate-180" aria-hidden="true" />
          {intl.formatMessage(m("marketplace.install.back"), { name: item.name })}
        </Link>
      </Button>
      <header className="flex items-start gap-4">
        <ItemIcon catalog={item.catalog} item={item.id} hasIcon={Boolean(item.icon)} size="lg" />
        <div className="flex min-w-0 flex-col gap-1">
          <h1 className="font-semibold text-2xl">
            {intl.formatMessage(m("marketplace.install.heading"), {
              name: item.name,
              version: item.version,
            })}
          </h1>
          <div className="flex flex-wrap gap-1.5">
            <LicenseLabel licenseClass={item.licenseClass} />
            <TrustBadge official={item.official} catalogTitle={item.catalogTitle} />
          </div>
        </div>
      </header>
      {steps.length > 1 ? <Steps steps={steps} at={Math.min(at, steps.length - 1)} /> : null}

      {blocker ? (
        <Alert tone="warning" title={intl.formatMessage(m("marketplace.install.blocked"))}>
          {blocker}
        </Alert>
      ) : null}
      {!item.fit.ok ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("marketplace.item.fit"))}</CardTitle>
          </CardHeader>
          <CardContent>
            <FitList fit={item.fit} />
          </CardContent>
        </Card>
      ) : null}

      {step === "where" ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("marketplace.install.whereTitle"))}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            {places.length > 1 ? (
              <RadioGroup
                value={place ?? ""}
                onValueChange={(v) => setChosenPlace(v as Place)}
                aria-label={intl.formatMessage(m("marketplace.install.whereTitle"))}
              >
                {places.map((p) => (
                  <div key={p} className="flex items-start gap-2">
                    <RadioGroupItem id={`place-${p}`} value={p} />
                    <div className="flex flex-col gap-0.5">
                      <Label htmlFor={`place-${p}`}>
                        {intl.formatMessage(m("marketplace.install.placeTitle"), { place: p })}
                      </Label>
                      <p className="text-muted-foreground text-xs">
                        {intl.formatMessage(m("marketplace.install.placeHelp"), {
                          place: p,
                          kind: item.kind,
                        })}
                      </p>
                    </div>
                  </div>
                ))}
              </RadioGroup>
            ) : null}
            {place === "account" && accounts.isSuccess && accountChoices.length === 0 ? (
              <NoAccountYet
                icon={Store}
                title={intl.formatMessage(m("marketplace.install.noAccount"))}
                help={intl.formatMessage(m("marketplace.install.noAccountHelp"))}
                ask={intl.formatMessage(m("marketplace.install.noAccountAsk"))}
                open={intl.formatMessage(m("marketplace.install.openAccount"))}
              />
            ) : place === "account" ? (
              <Field
                label={intl.formatMessage(m("marketplace.install.account"))}
                {...(show && placeProblem ? { error: placeProblem } : {})}
              >
                <Select value={chosenAccount} onValueChange={setAccount}>
                  <SelectTrigger>
                    <SelectValue
                      placeholder={intl.formatMessage(m("marketplace.install.accountPick"))}
                    />
                  </SelectTrigger>
                  <SelectContent>
                    {accountChoices.map((a) => (
                      <SelectItem key={a.id} value={a.id}>
                        {a.spec.name || a.spec.slug || a.id}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </Field>
            ) : null}
          </CardContent>
        </Card>
      ) : null}

      {step === "settings" ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("marketplace.install.settingsTitle"))}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            {inputs.map((input) => (
              <RecipeField
                key={input.name}
                input={input}
                note={
                  input.type === "domain" &&
                  !input.required &&
                  !item.temporaryNames &&
                  servesAt(recipeOf(item), input.name)
                    ? intl.formatMessage(m("marketplace.install.domainPort"))
                    : undefined
                }
                value={current(input)}
                error={show ? problems[input.name] : undefined}
                account={chosenAccount}
                onChange={(v) => setValues((vs) => ({ ...vs, [input.name]: v }))}
              />
            ))}
            {secret ? (
              <p className="text-muted-foreground text-xs">
                {intl.formatMessage(m("marketplace.install.secrets"))}
              </p>
            ) : null}
          </CardContent>
        </Card>
      ) : null}

      {step === "permissions" && item.addon ? (
        <PermissionsList addon={item.addon}>
          <div className="flex items-start gap-2">
            <Checkbox
              id={approveId}
              checked={approved}
              onCheckedChange={(v) => setApproved(v === true)}
            />
            <div className="flex flex-col gap-0.5">
              <Label htmlFor={approveId}>
                {intl.formatMessage(m("marketplace.install.approve"), { name: item.addon.name })}
              </Label>
              {show && !approved ? (
                <p className="text-critical-danger text-xs" role="alert">
                  {intl.formatMessage(m("marketplace.install.approveMissing"))}
                </p>
              ) : null}
            </div>
          </div>
        </PermissionsList>
      ) : null}

      {step === "license" && item.notice ? (
        <section
          data-critical=""
          className="critical-area flex flex-col gap-3 rounded-lg border-2 border-critical-warning p-4 text-sm"
        >
          <h2 className="font-semibold">
            {intl.formatMessage(m("marketplace.license.noticeTitle"), {
              class: selector(item.licenseClass),
            })}
          </h2>
          <p>{item.notice}</p>
          <div className="flex items-start gap-2">
            <Checkbox
              id={acceptId}
              checked={accepted}
              onCheckedChange={(v) => setAccepted(v === true)}
            />
            <div className="flex flex-col gap-0.5">
              <Label htmlFor={acceptId}>
                {intl.formatMessage(m("marketplace.install.accept"), {
                  name: item.name,
                  license: item.license,
                })}
              </Label>
              {show && !accepted ? (
                <p className="text-critical-danger text-xs" role="alert">
                  {intl.formatMessage(m("marketplace.install.acceptMissing"))}
                </p>
              ) : null}
            </div>
          </div>
        </section>
      ) : null}

      {step === "review" ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("marketplace.install.reviewTitle"))}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-2 text-sm">
            <p>
              {intl.formatMessage(m("marketplace.install.reviewWhere"), {
                place: place ?? "server",
                account: accountChoices.find((a) => a.id === chosenAccount)?.spec.name ?? "",
              })}
            </p>
            <p className="text-muted-foreground">
              {intl.formatMessage(m("marketplace.install.reviewHelp"))}
            </p>
          </CardContent>
        </Card>
      ) : null}

      <div className="flex flex-wrap justify-between gap-2">
        {at > 0 ? (
          <Button type="button" variant="ghost" onClick={() => setAt(at - 1)}>
            {intl.formatMessage(m("marketplace.install.previous"))}
          </Button>
        ) : (
          <span />
        )}
        <Button type="submit" disabled={step === "review" && blocker !== undefined}>
          {step === "review"
            ? intl.formatMessage(m("marketplace.install.review"))
            : intl.formatMessage(m("marketplace.install.continue"))}
        </Button>
      </div>
      {change.dialog}
    </Form>
  );
}

export default withMarketplaceMessages(Install);
