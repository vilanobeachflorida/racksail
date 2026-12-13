import { Link } from "@tanstack/react-router";
import { ArrowLeft, LayoutTemplate } from "lucide-react";
import { type FormEvent, useId, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Checkbox } from "@/design/components/ui/choice";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/design/components/ui/dialog";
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
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { designMessages } from "@/design/messages";
import { ApiError } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import {
  type CatalogItem,
  installTemplate,
  templateIconPath,
  useTemplate,
  useTemplates,
  type Zone,
} from "../api";
import { m } from "../i18n";
import {
  type DraftRecord,
  fillTemplate,
  hasRecord,
  isRecordType,
  readTemplate,
  relativeName,
  type TemplateInput,
  templateInputValid,
} from "../model";
import { useDnsChange } from "../parts";

/** Whether the catalog isn't there to ask, as with the marketplace module off. */
function catalogMissing(error: unknown): boolean {
  return error instanceof ApiError && (error.code === "core.unavailable" || error.status === 404);
}

/** Where templates come from, for when there are none to offer. */
function NoTemplates() {
  const intl = useIntl();
  const allowed = usePermission();
  return (
    <EmptyState
      icon={LayoutTemplate}
      title={intl.formatMessage(m("dns.templates.none"))}
      description={intl.formatMessage(m("dns.templates.noneHelp"))}
      {...(allowed("core.module.update")
        ? {
            action: (
              <Button variant="outline" asChild>
                <Link to="/settings/modules">{intl.formatMessage(m("dns.templates.modules"))}</Link>
              </Button>
            ),
          }
        : {})}
    />
  );
}

/** The templates the catalogs offer, to choose one from. */
function TemplateList({ onChoose }: { onChoose: (item: CatalogItem) => void }) {
  const intl = useIntl();
  const templates = useTemplates();
  if (templates.isPending) {
    return (
      <div className="flex flex-col gap-2" aria-busy="true">
        <Skeleton className="h-14 w-full" />
        <Skeleton className="h-14 w-full" />
        <Skeleton className="h-14 w-full" />
      </div>
    );
  }
  if (templates.isError) {
    return catalogMissing(templates.error) ? (
      <NoTemplates />
    ) : (
      <ErrorState
        title={intl.formatMessage(m("dns.templates.failed"))}
        error={templates.error}
        onRetry={() => void templates.refetch()}
      />
    );
  }
  if (templates.data.length === 0) {
    return <NoTemplates />;
  }
  return (
    <ul className="flex flex-col gap-2">
      {templates.data.map((item) => (
        <li key={`${item.catalog}/${item.id}`}>
          <button
            type="button"
            className="flex w-full items-center gap-3 rounded-lg border border-border bg-card p-3 text-start hover:bg-accent focus-visible:focus-ring"
            onClick={() => onChoose(item)}
          >
            {item.icon ? (
              <img src={templateIconPath(item)} alt="" className="size-8 shrink-0 rounded-md" />
            ) : (
              <LayoutTemplate
                className="size-8 shrink-0 text-muted-foreground"
                aria-hidden="true"
              />
            )}
            <span className="flex min-w-0 flex-col">
              <span className="flex flex-wrap items-center gap-2 font-medium">
                {item.name}
                {item.official ? null : (
                  <Badge variant="outline">
                    {intl.formatMessage(m("dns.templates.thirdParty"))}
                  </Badge>
                )}
              </span>
              <span className="text-muted-foreground text-sm">{item.summary}</span>
            </span>
          </button>
        </li>
      ))}
    </ul>
  );
}

/** One input of a template. */
function InputField({
  input,
  value,
  onChange,
  invalid,
}: {
  input: TemplateInput;
  value: string;
  onChange: (value: string) => void;
  invalid: boolean;
}) {
  const intl = useIntl();
  const error = invalid
    ? intl.formatMessage(
        m(value === "" ? "dns.templates.inputMissing" : "dns.templates.inputInvalid"),
      )
    : undefined;
  if (input.type === "boolean") {
    const id = `template-${input.name}`;
    return (
      <div className="flex items-start gap-2">
        <Checkbox
          id={id}
          checked={value === "true"}
          onCheckedChange={(v) => onChange(v === true ? "true" : "false")}
        />
        <div className="flex flex-col gap-0.5">
          <Label htmlFor={id}>{input.label}</Label>
          {input.description ? (
            <p className="text-muted-foreground text-xs">{input.description}</p>
          ) : null}
        </div>
      </div>
    );
  }
  return (
    <Field
      label={input.label}
      {...(input.description ? { description: input.description } : {})}
      error={error}
      required={input.required}
      requiredLabel={intl.formatMessage(m("dns.templates.required"))}
    >
      {(control) =>
        input.options ? (
          <Select value={value} onValueChange={onChange}>
            <SelectTrigger {...control} className="max-w-md">
              <SelectValue placeholder={intl.formatMessage(m("dns.owner.choose"))} />
            </SelectTrigger>
            <SelectContent>
              {input.options.map((o) => (
                <SelectItem key={o.value} value={o.value}>
                  {o.label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        ) : (
          <Input
            {...control}
            value={value}
            onChange={(e) => onChange(e.target.value)}
            type={input.type === "integer" ? "number" : "text"}
            spellCheck={false}
            autoCapitalize="none"
            translate="no"
          />
        )
      }
    </Field>
  );
}

/** A template's inputs, and the records it adds with them. */
function TemplateForm({
  zone,
  rows,
  item,
  onBack,
  onClose,
}: {
  zone: Zone;
  rows: readonly DraftRecord[];
  item: CatalogItem;
  onBack: () => void;
  onClose: () => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const detail = useTemplate(item.catalog, item.id);
  const change = useDnsChange();
  const formId = useId();
  const recipe = useMemo(() => readTemplate(detail.data?.recipe), [detail.data]);
  const [values, setValues] = useState<Record<string, string>>({});
  const [accepted, setAccepted] = useState(false);
  const [tried, setTried] = useState(false);
  const givenValue = (input: TemplateInput) => values[input.name] ?? input.defaultValue ?? "";
  const filled = useMemo(() => {
    const given: Record<string, string> = {};
    for (const input of recipe.inputs) {
      given[input.name] = values[input.name] ?? input.defaultValue ?? "";
    }
    return given;
  }, [recipe.inputs, values]);

  if (detail.isPending) {
    return <Skeleton className="h-48 w-full" />;
  }
  if (detail.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("dns.templates.failed"))}
        error={detail.error}
        onRetry={() => void detail.refetch()}
      />
    );
  }
  const notice = detail.data.notice;
  const unfit = detail.data.fits;
  const planned = recipe.records.map((r) => ({
    name: relativeName(fillTemplate(r.name, filled), zone.spec.name),
    type: r.type,
    value: fillTemplate(r.value, filled),
  }));
  const submit = (event: FormEvent) => {
    event.preventDefault();
    setTried(true);
    if (
      !recipe.zoneInput ||
      unfit ||
      (notice && !accepted) ||
      recipe.inputs.some((input) => !templateInputValid(input, givenValue(input)))
    ) {
      return;
    }
    const inputs: Record<string, unknown> = { [recipe.zoneInput]: zone.id };
    for (const input of recipe.inputs) {
      const v = givenValue(input);
      if (v !== "") {
        inputs[input.name] =
          input.type === "integer" ? Number(v) : input.type === "boolean" ? v === "true" : v;
      }
    }
    change.start({
      title: intl.formatMessage(m("dns.templates.preview"), {
        template: item.name,
        zone: zone.spec.name,
      }),
      send: (options) =>
        installTemplate(
          api,
          {
            catalog: item.catalog,
            item: item.id,
            scope: zone.scope,
            inputs,
            ...(notice ? { acceptLicense: true } : {}),
          },
          options,
        ),
      onApplied: onClose,
    });
  };
  return (
    <>
      <Form id={formId} onSubmit={submit} className="flex flex-col gap-4">
        <div className="flex items-center gap-2">
          <Button variant="ghost" size="sm" onClick={onBack}>
            <ArrowLeft aria-hidden="true" className="rtl:rotate-180" />
            {intl.formatMessage(m("dns.templates.back"))}
          </Button>
        </div>
        <div className="flex flex-col gap-1">
          <h3 className="font-semibold">{item.name}</h3>
          <p className="text-muted-foreground text-sm">{item.summary}</p>
        </div>
        {unfit ? <Alert tone="warning">{unfit}</Alert> : null}
        {recipe.zoneInput ? null : (
          <Alert tone="warning">{intl.formatMessage(m("dns.templates.noZoneInput"))}</Alert>
        )}
        {recipe.inputs.map((input) => (
          <InputField
            key={input.name}
            input={input}
            value={givenValue(input)}
            onChange={(v) => setValues((current) => ({ ...current, [input.name]: v }))}
            invalid={tried && !templateInputValid(input, givenValue(input))}
          />
        ))}
        {notice ? (
          <Alert tone="info">
            <p>{notice}</p>
            <div className="mt-2 flex items-center gap-2">
              <Checkbox
                id={`${formId}-accept`}
                checked={accepted}
                onCheckedChange={(v) => setAccepted(v === true)}
              />
              <Label htmlFor={`${formId}-accept`}>
                {intl.formatMessage(m("dns.templates.accept"))}
              </Label>
            </div>
          </Alert>
        ) : null}
        <section className="flex flex-col gap-2" aria-labelledby={`${formId}-records`}>
          <h4 id={`${formId}-records`} className="font-medium text-sm">
            {intl.formatMessage(m("dns.templates.records"), { count: planned.length })}
          </h4>
          <ul className="flex flex-col gap-1 rounded-md border border-border p-3">
            {planned.map((r, i) => {
              const there = isRecordType(r.type) && hasRecord(rows, { ...r, type: r.type });
              return (
                <li
                  // biome-ignore lint/suspicious/noArrayIndexKey: a recipe can list the same record twice
                  key={i}
                  className="flex flex-wrap items-baseline gap-2 text-sm"
                >
                  <span className="font-medium" translate="no">
                    {r.name}
                  </span>
                  <Badge variant="outline" translate="no">
                    {r.type}
                  </Badge>
                  <code className="break-all font-mono text-xs" translate="no">
                    {r.value}
                  </code>
                  {there ? (
                    <span className="text-muted-foreground text-xs">
                      {intl.formatMessage(m("dns.templates.there"))}
                    </span>
                  ) : null}
                </li>
              );
            })}
          </ul>
        </section>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            {intl.formatMessage(designMessages.cancel)}
          </Button>
          <Button type="submit" disabled={Boolean(unfit) || !recipe.zoneInput}>
            {intl.formatMessage(m("dns.action.preview"))}
          </Button>
        </DialogFooter>
      </Form>
      {change.dialog}
    </>
  );
}

/**
 * Adds the records a service needs, such as a mail provider's, from the
 * templates the catalogs offer: one change, with its preview and undo.
 */
export function TemplatesDialog({
  zone,
  rows,
  onClose,
}: {
  zone: Zone;
  rows: readonly DraftRecord[];
  onClose: () => void;
}) {
  const intl = useIntl();
  const [chosen, setChosen] = useState<CatalogItem | null>(null);
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="max-w-2xl">
        <DialogHeader>
          <DialogTitle>{intl.formatMessage(m("dns.templates.title"))}</DialogTitle>
          <DialogDescription>
            {intl.formatMessage(m("dns.templates.description"), { zone: zone.spec.name })}
          </DialogDescription>
        </DialogHeader>
        {chosen ? (
          <TemplateForm
            zone={zone}
            rows={rows}
            item={chosen}
            onBack={() => setChosen(null)}
            onClose={onClose}
          />
        ) : (
          <TemplateList onChoose={setChosen} />
        )}
      </DialogContent>
    </Dialog>
  );
}
