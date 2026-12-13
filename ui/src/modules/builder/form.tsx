import { Plus, Trash2 } from "lucide-react";
import { type FormEvent, useId, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Checkbox, Switch } from "@/design/components/ui/choice";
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
import { useFormat } from "@/lib/format";
import {
  changeRuntime,
  changeVersion,
  type Draft,
  followLine,
  groupExtensions,
  isLine,
  type Offer,
  type Runtime,
  type RuntimeOption,
  runtimes,
  toggleExtension,
  versionOf,
  versionsOf,
} from "./editor";
import { m } from "./messages";
import { OptionReason, useOptionSummary } from "./reasons";

export interface RecipeFormProps {
  offers: readonly Offer[];
  draft: Draft;
  onChange: (draft: Draft) => void;
  onSubmit: () => void;
  busy?: boolean;
  /** The runtime of a recipe that exists can't change. */
  lockRuntime?: boolean;
  submitLabel: string;
}

/**
 * The build form: a runtime and its version, the extensions and options
 * the version can be built with, and php.ini defaults. What a version
 * can't build is shown disabled, with the reason.
 */
export function RecipeForm({
  offers,
  draft,
  onChange,
  onSubmit,
  busy,
  lockRuntime,
  submitLabel,
}: RecipeFormProps) {
  const intl = useIntl();
  const f = useFormat();
  const ids = useId();
  const [dropped, setDropped] = useState<string[]>([]);
  const version = versionOf(offers, draft.runtime, draft.version);
  const newest = versionsOf(offers, draft.runtime);
  // A recipe pinned to an older release keeps it among the choices.
  const versions =
    version && !newest.some((v) => v.version === version.version) ? [...newest, version] : newest;
  const submit = (event: FormEvent) => {
    event.preventDefault();
    onSubmit();
  };
  return (
    <Form className="flex flex-col gap-6" onSubmit={submit} aria-label={submitLabel}>
      <Card aria-labelledby={`${ids}-runtime`}>
        <CardHeader>
          <CardTitle id={`${ids}-runtime`}>
            {intl.formatMessage(m("builder.form.runtime"))}
          </CardTitle>
          <CardDescription>{intl.formatMessage(m("builder.form.runtimeHelp"))}</CardDescription>
        </CardHeader>
        <CardContent className="grid gap-4 sm:grid-cols-2">
          <Field label={intl.formatMessage(m("builder.form.runtimeLabel"))}>
            <Select
              value={draft.runtime}
              disabled={lockRuntime}
              onValueChange={(value) => {
                setDropped([]);
                onChange(changeRuntime(offers, value as Runtime));
              }}
            >
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {runtimes.map((rt) => (
                  <SelectItem key={rt} value={rt}>
                    {intl.formatMessage(m(`builder.runtime.${rt}`))}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </Field>
          <Field
            label={intl.formatMessage(m("builder.form.version"))}
            description={
              version
                ? intl.formatMessage(m("builder.form.versionRoot"), {
                    debian: version.debian,
                    download: f.bytes(version.downloadBytes ?? 0),
                  })
                : undefined
            }
          >
            <Select
              value={version?.version ?? ""}
              onValueChange={(value) => {
                const next = changeVersion(draft, offers, value);
                setDropped(next.dropped);
                onChange(next.draft);
              }}
            >
              <SelectTrigger>
                <SelectValue placeholder={intl.formatMessage(m("builder.form.versionPick"))} />
              </SelectTrigger>
              <SelectContent>
                {versions.map((v) => (
                  <SelectItem key={v.version} value={v.version}>
                    {v.endOfLife
                      ? intl.formatMessage(m("builder.form.versionEol"), { version: v.version })
                      : v.version}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </Field>
          {version ? (
            <div className="flex items-start gap-3 sm:col-span-2">
              <Switch
                id={`${ids}-follow`}
                checked={isLine(draft.version)}
                onCheckedChange={(on) => onChange(followLine(draft, offers, on))}
                aria-describedby={`${ids}-follow-help`}
              />
              <div className="flex flex-col gap-1">
                <Label htmlFor={`${ids}-follow`}>
                  {intl.formatMessage(m("builder.form.follow"), { line: version.line })}
                </Label>
                <p id={`${ids}-follow-help`} className="text-muted-foreground text-xs">
                  {intl.formatMessage(m("builder.form.followHelp"))}
                </p>
              </div>
            </div>
          ) : null}
          {version?.endOfLife ? (
            <Alert
              tone="warning"
              className="sm:col-span-2"
              title={intl.formatMessage(m("builder.form.eolTitle"))}
            >
              {intl.formatMessage(m("builder.form.eolBody"), {
                runtime: intl.formatMessage(m(`builder.runtime.${draft.runtime}`)),
                line: version.line,
              })}
            </Alert>
          ) : null}
          {dropped.length > 0 ? (
            <Alert tone="info" className="sm:col-span-2">
              {intl.formatMessage(m("builder.form.dropped"), {
                names: intl.formatList(dropped, { type: "conjunction" }),
              })}
            </Alert>
          ) : null}
        </CardContent>
      </Card>

      {draft.runtime === "php" && version ? (
        <Extensions draft={draft} version={version} onChange={onChange} />
      ) : null}

      {(version?.flags ?? []).length > 0 ? (
        <Card aria-labelledby={`${ids}-flags`}>
          <CardHeader>
            <CardTitle id={`${ids}-flags`}>{intl.formatMessage(m("builder.form.flags"))}</CardTitle>
            <CardDescription>{intl.formatMessage(m("builder.form.flagsHelp"))}</CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            {(version?.flags ?? []).map((option) => (
              <OptionRow
                key={option.name}
                option={option}
                summaryId={`builder.flag.${draft.runtime}.${option.name}`}
                checked={draft.flags.includes(option.name)}
                onCheckedChange={(on) =>
                  onChange({
                    ...draft,
                    flags: on
                      ? [...draft.flags, option.name]
                      : draft.flags.filter((x) => x !== option.name),
                  })
                }
              />
            ))}
          </CardContent>
        </Card>
      ) : null}

      {draft.runtime === "php" ? <IniDefaults draft={draft} onChange={onChange} /> : null}

      <div className="flex justify-end">
        <Button type="submit" busy={busy} disabled={!version}>
          {submitLabel}
        </Button>
      </div>
    </Form>
  );
}

/** A checkbox for an extension or a build option, disabled with its reason when it can't be built. */
function OptionRow({
  option,
  summaryId,
  checked,
  onCheckedChange,
  release,
  onReleaseChange,
}: {
  option: RuntimeOption;
  /** The catalog's id of what the option is for. */
  summaryId: string;
  checked: boolean;
  onCheckedChange: (on: boolean) => void;
  release?: string;
  onReleaseChange?: (release: string) => void;
}) {
  const intl = useIntl();
  const id = useId();
  const summary = useOptionSummary(summaryId, option);
  const releases = option.versions ?? [];
  return (
    <div className="flex flex-wrap items-start gap-3" data-option={option.name}>
      <Checkbox
        id={id}
        checked={checked}
        disabled={!option.available}
        onCheckedChange={(state) => onCheckedChange(state === true)}
        aria-describedby={`${id}-about`}
        className="mt-0.5"
      />
      <div className="flex min-w-0 flex-1 flex-col gap-0.5">
        <Label htmlFor={id} className={option.available ? undefined : "text-muted-foreground"}>
          <span translate="no" className="font-mono">
            {option.name}
          </span>
          {releases.length > 0 && !checked ? (
            <Badge variant="outline">
              {intl.formatMessage(m("builder.form.pecl"), { version: releases[0] })}
            </Badge>
          ) : null}
        </Label>
        <p id={`${id}-about`} className="text-muted-foreground text-xs">
          {option.available ? summary : <OptionReason option={option} />}
        </p>
      </div>
      {checked && releases.length > 0 ? (
        releases.length > 1 && onReleaseChange ? (
          <Select value={release ?? releases[0]} onValueChange={onReleaseChange}>
            <SelectTrigger
              className="w-32"
              aria-label={intl.formatMessage(m("builder.form.release"), { extension: option.name })}
            >
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {releases.map((r) => (
                <SelectItem key={r} value={r}>
                  {r}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        ) : (
          <span className="text-muted-foreground text-xs">
            {intl.formatMessage(m("builder.form.pecl"), { version: release || releases[0] })}
          </span>
        )
      ) : null}
    </div>
  );
}

/** The extension checklist of a PHP version, with a filter. */
function Extensions({
  draft,
  version,
  onChange,
}: {
  draft: Draft;
  version: NonNullable<ReturnType<typeof versionOf>>;
  onChange: (draft: Draft) => void;
}) {
  const intl = useIntl();
  const ids = useId();
  const [filter, setFilter] = useState("");
  const groups = useMemo(() => groupExtensions(version), [version]);
  const matches = (o: RuntimeOption) =>
    filter.trim() === "" ||
    o.name.includes(filter.trim().toLowerCase()) ||
    draft.extensions[o.name] !== undefined;
  const selected = Object.keys(draft.extensions).length;
  const group = (title: string, options: RuntimeOption[]) => {
    const shown = options.filter(matches);
    if (shown.length === 0) {
      return null;
    }
    return (
      <fieldset className="flex flex-col gap-3">
        <legend className="mb-2 font-medium text-sm">{title}</legend>
        <div className="grid gap-3 md:grid-cols-2">
          {shown.map((option) => (
            <OptionRow
              key={option.name}
              option={option}
              summaryId={`builder.extension.${option.name}`}
              checked={draft.extensions[option.name] !== undefined}
              release={draft.extensions[option.name]}
              onCheckedChange={(on) => onChange(toggleExtension(draft, version, option.name, on))}
              onReleaseChange={(release) =>
                onChange({ ...draft, extensions: { ...draft.extensions, [option.name]: release } })
              }
            />
          ))}
        </div>
      </fieldset>
    );
  };
  return (
    <Card aria-labelledby={`${ids}-extensions`}>
      <CardHeader>
        <CardTitle id={`${ids}-extensions`}>
          {intl.formatMessage(m("builder.form.extensions"), { count: selected })}
        </CardTitle>
        <CardDescription>
          {intl.formatMessage(m("builder.form.included"), {
            names: intl.formatList(version.included ?? [], { type: "conjunction" }),
          })}
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-6">
        <Field label={intl.formatMessage(m("builder.form.filter"))}>
          <Input
            type="search"
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
            placeholder={intl.formatMessage(m("builder.form.filterPlaceholder"))}
          />
        </Field>
        {group(intl.formatMessage(m("builder.form.bundled")), groups.bundled)}
        {group(intl.formatMessage(m("builder.form.peclGroup")), groups.pecl)}
      </CardContent>
    </Card>
  );
}

/** The php.ini defaults the build carries. */
function IniDefaults({ draft, onChange }: { draft: Draft; onChange: (draft: Draft) => void }) {
  const intl = useIntl();
  const ids = useId();
  const set = (i: number, row: { key: string; value: string }) =>
    onChange({ ...draft, ini: draft.ini.map((r, j) => (j === i ? row : r)) });
  return (
    <Card aria-labelledby={`${ids}-ini`}>
      <CardHeader>
        <CardTitle id={`${ids}-ini`}>{intl.formatMessage(m("builder.form.ini"))}</CardTitle>
        <CardDescription>{intl.formatMessage(m("builder.form.iniHelp"))}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {draft.ini.map((row, i) => (
          // Rows have no identity of their own but their place.
          // biome-ignore lint/suspicious/noArrayIndexKey: rows are edited in place
          <div key={i} className="flex flex-wrap items-end gap-2">
            <Field className="min-w-40 flex-1" label={intl.formatMessage(m("builder.form.iniKey"))}>
              <Input
                value={row.key}
                translate="no"
                className="font-mono"
                placeholder="memory_limit"
                onChange={(e) => set(i, { ...row, key: e.target.value })}
              />
            </Field>
            <Field
              className="min-w-40 flex-1"
              label={intl.formatMessage(m("builder.form.iniValue"))}
            >
              <Input
                value={row.value}
                translate="no"
                className="font-mono"
                placeholder="256M"
                onChange={(e) => set(i, { ...row, value: e.target.value })}
              />
            </Field>
            <Button
              variant="ghost"
              size="icon"
              aria-label={intl.formatMessage(m("builder.form.iniRemove"), { key: row.key })}
              onClick={() => onChange({ ...draft, ini: draft.ini.filter((_, j) => j !== i) })}
            >
              <Trash2 aria-hidden="true" />
            </Button>
          </div>
        ))}
      </CardContent>
      <CardFooter>
        <Button
          variant="outline"
          onClick={() => onChange({ ...draft, ini: [...draft.ini, { key: "", value: "" }] })}
        >
          <Plus aria-hidden="true" />
          {intl.formatMessage(m("builder.form.iniAdd"))}
        </Button>
      </CardFooter>
    </Card>
  );
}
