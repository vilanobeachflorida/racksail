import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArrowLeft, Store } from "lucide-react";
import { type FormEvent, type ReactNode, useState } from "react";
import { useIntl } from "react-intl";
import { ChangeDialog, useChangeFlow } from "@/app/settings/change-flow";
import { Button } from "@/design/components/ui/button";
import { Checkbox } from "@/design/components/ui/choice";
import { Alert, Badge } from "@/design/components/ui/display";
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
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { cn } from "@/lib/utils";
import { m } from "../messages";

type Item = Schemas["ListedItem"];

/** A value a recipe asks for when it is installed, as its recipe describes it. */
interface RecipeInput {
  name: string;
  type:
    | "string"
    | "text"
    | "integer"
    | "boolean"
    | "select"
    | "domain"
    | "email"
    | "password"
    | "secret"
    | "resource";
  label: string;
  description?: string;
  default?: unknown;
  required?: boolean;
  options?: { value: string; label: string }[];
  pattern?: string;
  min?: number;
  max?: number;
}

/** Catalog items that make sites: apps and stacks that need the web module. */
function makesSites(item: Item): boolean {
  return (item.requires?.modules ?? []).includes("web");
}

/** The apps and stacks the catalogs offer for sites. */
function useSiteApps() {
  const api = useApi();
  return useQuery({
    queryKey: ["web", "catalog-apps"],
    queryFn: async () => {
      const lists = await Promise.all(
        (["app", "stack"] as const).map((kind) =>
          unwrap(api.GET("/api/v1/catalog/items", { params: { query: { kind } } })),
        ),
      );
      return lists.flatMap((l) => l.items ?? []).filter(makesSites);
    },
  });
}

/**
 * Adding a site by installing an app from a catalog: the apps that make
 * sites, then the values the chosen one's recipe asks for, then the
 * preview of everything it installs, applied as one change.
 */
export function CatalogApps({
  account,
  accountPicker,
  onBack,
  onInstalled,
}: {
  account: string;
  accountPicker: ReactNode;
  onBack: () => void;
  onInstalled: () => void;
}) {
  const intl = useIntl();
  const apps = useSiteApps();
  const [chosen, setChosen] = useState<Item | null>(null);
  if (chosen) {
    return (
      <Install
        item={chosen}
        account={account}
        accountPicker={accountPicker}
        onBack={() => setChosen(null)}
        onInstalled={onInstalled}
      />
    );
  }
  const back = (
    <Button type="button" variant="ghost" className="w-fit" onClick={onBack}>
      <ArrowLeft className="rtl:rotate-180" aria-hidden="true" />
      {intl.formatMessage(m("web.new.previous"))}
    </Button>
  );
  if (apps.isPending) {
    return (
      <div className="grid gap-3 sm:grid-cols-2">
        <Skeleton className="h-24 w-full" />
        <Skeleton className="h-24 w-full" />
      </div>
    );
  }
  if (apps.isError) {
    return (
      <div className="flex flex-col gap-4">
        <ErrorState
          title={intl.formatMessage(m("web.catalog.failed"))}
          error={apps.error}
          onRetry={() => void apps.refetch()}
        />
        {back}
      </div>
    );
  }
  const items = apps.data ?? [];
  if (items.length === 0) {
    return (
      <div className="flex flex-col gap-4">
        <EmptyState
          icon={Store}
          title={intl.formatMessage(m("web.catalog.none"))}
          description={intl.formatMessage(m("web.catalog.noneHelp"))}
          action={
            <Button asChild variant="outline">
              <Link to="/settings/modules">{intl.formatMessage(m("web.catalog.modules"))}</Link>
            </Button>
          }
        />
        {back}
      </div>
    );
  }
  return (
    <div className="flex flex-col gap-4">
      <ul className="grid gap-3 sm:grid-cols-2">
        {items.map((item) => (
          <li key={`${item.catalog}/${item.id}`}>
            <button
              type="button"
              onClick={() => setChosen(item)}
              className="flex h-full w-full flex-col items-start gap-1 rounded-lg border border-border bg-card p-4 text-start hover:bg-accent focus-visible:focus-ring"
            >
              <span className="flex w-full flex-wrap items-center gap-2">
                <span className="font-medium">{item.name}</span>
                <span className="text-muted-foreground text-xs">{item.version}</span>
                {item.licenseClass === "open-source" ? null : (
                  <Badge variant="warning">
                    {intl.formatMessage(m("web.catalog.license"), {
                      license: item.licenseClass === "free-to-use" ? "free" : item.licenseClass,
                    })}
                  </Badge>
                )}
                {item.official ? null : (
                  <Badge variant="outline">
                    {intl.formatMessage(m("web.catalog.thirdParty"), {
                      catalog: item.catalogTitle,
                    })}
                  </Badge>
                )}
              </span>
              <span className="text-muted-foreground text-sm">{item.summary}</span>
            </button>
          </li>
        ))}
      </ul>
      {back}
    </div>
  );
}

/** An input's value as the recipe wants it, from what was typed or picked. */
function typed(input: RecipeInput, value: unknown): unknown {
  if (input.type === "integer") {
    return value === "" || value === undefined ? undefined : Number(value);
  }
  if (input.type === "boolean") {
    return Boolean(value);
  }
  return value === "" ? undefined : value;
}

/** What is wrong with an input's value, or undefined. */
function problemOf(
  intl: ReturnType<typeof useIntl>,
  input: RecipeInput,
  value: unknown,
): string | undefined {
  const empty = value === undefined || value === "";
  if (input.required && empty && input.type !== "boolean") {
    return intl.formatMessage(m("web.catalog.required"));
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
        ? intl.formatMessage(m("web.catalog.between"), { min: input.min, max: input.max })
        : intl.formatMessage(m("web.catalog.whole"));
    }
  }
  if (
    input.type === "domain" &&
    !/^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$/.test(String(value))
  ) {
    return intl.formatMessage(m("web.new.domainInvalid"));
  }
  if (input.type === "email" && !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(String(value))) {
    return intl.formatMessage(m("web.catalog.email"));
  }
  if (input.pattern && !new RegExp(input.pattern).test(String(value))) {
    return intl.formatMessage(m("web.catalog.pattern"));
  }
  return undefined;
}

/** The values one item's recipe asks for, and installing it. */
function Install({
  item,
  account,
  accountPicker,
  onBack,
  onInstalled,
}: {
  item: Item;
  account: string;
  accountPicker: ReactNode;
  onBack: () => void;
  onInstalled: () => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const flow = useChangeFlow({ onApplied: onInstalled });
  const detail = useQuery({
    queryKey: ["web", "catalog-item", item.catalog, item.id],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/catalog/items/{catalog}/{item}", {
          params: { path: { catalog: item.catalog, item: item.id } },
        }),
      ),
  });
  const [values, setValues] = useState<Record<string, unknown>>({});
  const [accept, setAccept] = useState(false);
  const [tried, setTried] = useState(false);
  if (detail.isPending) {
    return <Skeleton className="h-48 w-full" />;
  }
  if (detail.isError || !detail.data) {
    return (
      <ErrorState
        title={intl.formatMessage(m("web.catalog.failed"))}
        error={detail.error}
        onRetry={() => void detail.refetch()}
      />
    );
  }
  const recipe = (detail.data.recipe ?? {}) as { inputs?: RecipeInput[] };
  const inputs = recipe.inputs ?? [];
  const current = (input: RecipeInput) =>
    input.name in values
      ? values[input.name]
      : (input.default ?? (input.type === "boolean" ? false : ""));
  const problems = Object.fromEntries(
    inputs.map((input) => [input.name, problemOf(intl, input, current(input))]),
  );
  const notice = detail.data.notice;
  const blocked = Boolean(detail.data.fits) || (Boolean(notice) && !accept) || !account;
  const secret = inputs.some((input) => input.type === "password" || input.type === "secret");
  const submit = (e: FormEvent) => {
    e.preventDefault();
    setTried(true);
    if (blocked || Object.values(problems).some(Boolean)) {
      return;
    }
    const given: Record<string, unknown> = {};
    for (const input of inputs) {
      const v = typed(input, current(input));
      if (v !== undefined) {
        given[input.name] = v;
      }
    }
    void flow.preview(
      (dryRun) =>
        unwrap(
          api.POST("/api/v1/catalog/install", {
            params: { query: { dryRun } },
            body: {
              catalog: item.catalog,
              item: item.id,
              scope: { level: "account", id: account },
              inputs: given,
              ...(notice ? { acceptLicense: accept } : {}),
            },
          }),
        ),
      // Passwords aren't kept with a preview, so applying sends them again.
      { resend: secret },
    );
  };
  const set = (name: string, value: unknown) => setValues((v) => ({ ...v, [name]: value }));
  return (
    <Form className="flex flex-col gap-5" onSubmit={submit}>
      <div className="flex flex-col gap-1">
        <h2 className="font-semibold text-lg">{item.name}</h2>
        <p className="text-muted-foreground text-sm">{item.summary}</p>
      </div>
      {detail.data.fits ? (
        <Alert tone="warning" title={intl.formatMessage(m("web.catalog.unfit"))}>
          {detail.data.fits}
        </Alert>
      ) : null}
      {accountPicker}
      {inputs.map((input) => (
        <RecipeField
          key={input.name}
          input={input}
          value={current(input)}
          error={tried ? problems[input.name] : undefined}
          onChange={(v) => set(input.name, v)}
        />
      ))}
      {notice ? (
        <div className="flex flex-col gap-2 rounded-lg border border-border p-3">
          <p className="text-sm">{notice}</p>
          <div className="flex items-center gap-2">
            <Checkbox
              id="accept-license"
              checked={accept}
              onCheckedChange={(v) => setAccept(v === true)}
            />
            <Label htmlFor="accept-license">{intl.formatMessage(m("web.catalog.accept"))}</Label>
          </div>
        </div>
      ) : null}
      <div className="flex flex-wrap justify-between gap-2">
        <Button type="button" variant="ghost" onClick={onBack}>
          {intl.formatMessage(m("web.new.previous"))}
        </Button>
        <Button type="submit" busy={flow.busy} disabled={Boolean(detail.data.fits)}>
          {intl.formatMessage(m("web.new.review"))}
        </Button>
      </div>
      <ChangeDialog flow={flow} />
    </Form>
  );
}

/** One of a recipe's inputs, as the control its type calls for. */
function RecipeField({
  input,
  value,
  error,
  onChange,
}: {
  input: RecipeInput;
  value: unknown;
  error: string | undefined;
  onChange: (value: unknown) => void;
}) {
  if (input.type === "boolean") {
    const id = `recipe-${input.name}`;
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
      {...(input.description ? { description: input.description } : {})}
      {...(error ? { error } : {})}
    >
      {input.type === "select" ? (
        <Select value={text} onValueChange={onChange}>
          <SelectTrigger>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {(input.options ?? []).map((o) => (
              <SelectItem key={o.value} value={o.value}>
                {o.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      ) : input.type === "text" ? (
        <Textarea value={text} onChange={(e) => onChange(e.target.value)} />
      ) : (
        <Input
          value={text}
          className={cn(input.type === "resource" && "font-mono")}
          type={
            input.type === "password" || input.type === "secret"
              ? "password"
              : input.type === "integer"
                ? "number"
                : input.type === "email"
                  ? "email"
                  : "text"
          }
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
