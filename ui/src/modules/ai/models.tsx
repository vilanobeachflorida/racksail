import { useQueries, useQuery } from "@tanstack/react-query";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { isOn, useModuleStates, usePermission } from "@/app/modules";
import { newIdempotencyKey } from "@/app/screens/changes/api";
import {
  type ChangeOptions,
  createResource,
  deleteResource,
  runAction,
  updateResource,
} from "@/app/screens/resources/api";
import { useResourceUpdates } from "@/app/settings/live";
import { Button } from "@/design/components/ui/button";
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
import { StatusDot } from "@/design/components/ui/states";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { codedText } from "@/lib/coded";
import {
  kindNames,
  type LocalSpec,
  type LocalStatus,
  type Model,
  type ModelSpec,
  type ModelStatus,
  type SizeClass,
  useStatus,
  useTyped,
} from "./api";
import { DownloadBar, formatBytes } from "./download";
import { m } from "./ids";
import { AiScreen, Gate, phaseStatus, ScreenHeader, Section, useAiChange } from "./parts";

type CatalogItem = Schemas["ListedItem"];

/** The memory each size class of model needs, in MB, as the server recommends by. */
export const sizeClassMB: Record<SizeClass, number> = { small: 4096, medium: 8192, large: 16384 };

/** What a model's recipe says of it, for the picker. */
export interface RecipeModel {
  family?: string;
  parameters?: string;
  quantization?: string;
  contextLength?: number;
  size?: SizeClass;
  capabilities?: string[];
}

/**
 * The catalog's model the picker recommends: of those of the size class
 * the server's memory fits, or failing that of those that fit its room,
 * the largest, open source first.
 */
export function recommendedItem(
  items: readonly CatalogItem[],
  recommended: SizeClass | undefined,
  sizeOf: (item: CatalogItem) => SizeClass | undefined = () => undefined,
): CatalogItem | undefined {
  if (!recommended) {
    return undefined;
  }
  const room = sizeClassMB[recommended];
  const ofClass = items.filter((i) => sizeOf(i) === recommended);
  const fitting =
    ofClass.length > 0 ? ofClass : items.filter((i) => (i.requires?.memoryMB ?? 0) <= room);
  return [...fitting].sort(
    (a, b) =>
      Number(b.licenseClass === "open-source") - Number(a.licenseClass === "open-source") ||
      (b.requires?.memoryMB ?? 0) - (a.requires?.memoryMB ?? 0),
  )[0];
}

const sizes: readonly SizeClass[] = ["small", "medium", "large"];

function keyed(options: ChangeOptions) {
  return {
    ...(options.dryRun ? { query: { dryRun: true } } : {}),
    header: { "Idempotency-Key": options.idempotencyKey ?? newIdempotencyKey() },
  };
}

/** A downloaded model's row: how far its download is, how fast it answers, and what can be done with it. */
function ModelRow({
  model,
  inUse,
  onUse,
  onSpeed,
  onDelete,
}: {
  model: Model;
  inUse: boolean;
  onUse: () => void;
  onSpeed: () => void;
  onDelete: () => void;
}) {
  const intl = useIntl();
  const allowed = usePermission();
  const verified = model.status?.verified ?? false;
  const title = model.spec.title || model.spec.name;
  return (
    <li className="flex flex-col gap-2 px-3 py-3">
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium">{title}</span>
        <Badge variant="outline">
          {intl.formatMessage(m("ai.models.size"), { size: model.spec.size })}
        </Badge>
        {inUse ? <Badge variant="accent">{intl.formatMessage(m("ai.models.inUse"))}</Badge> : null}
        <span className="ms-auto">
          <StatusDot
            status={verified ? "ok" : phaseStatus(model.status?.phase)}
            label={
              verified
                ? intl.formatMessage(m("ai.models.ready"))
                : intl.formatMessage(m("ai.models.downloading"))
            }
          />
        </span>
      </div>
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(m("ai.models.facts"), {
          size: formatBytes(intl, model.spec.sizeBytes),
          license: model.spec.license ?? "-",
        })}
        {model.status?.tokensPerSecond
          ? ` ${intl.formatMessage(m("ai.models.speed"), {
              tokens: intl.formatNumber(model.status.tokensPerSecond, { maximumFractionDigits: 1 }),
              prompt: intl.formatNumber(model.status.promptPerSecond ?? 0, {
                maximumFractionDigits: 0,
              }),
            })}`
          : ""}
      </p>
      <DownloadBar id={model.id} title={title} enabled={!verified} />
      {model.status?.message && !verified ? (
        <p className="text-muted-foreground text-xs">{codedText(intl, model.status)}</p>
      ) : null}
      <div className="flex flex-wrap gap-2">
        {!inUse && verified && allowed("ai.local.update") ? (
          <Button size="sm" onClick={onUse}>
            {intl.formatMessage(m("ai.models.use"))}
          </Button>
        ) : null}
        {verified && allowed("ai.model.speed_test") ? (
          <Button size="sm" variant="outline" onClick={onSpeed}>
            {intl.formatMessage(m("ai.models.speedTest"))}
          </Button>
        ) : null}
        {!inUse && allowed("ai.model.delete") ? (
          <Button size="sm" variant="ghost" onClick={onDelete}>
            {intl.formatMessage(m("ai.models.delete"))}
          </Button>
        ) : null}
      </div>
      {inUse && allowed("ai.model.delete") ? (
        <p className="text-muted-foreground text-xs">
          {intl.formatMessage(m("ai.models.inUseKeep"))}
        </p>
      ) : null}
    </li>
  );
}

/** The local model service's caps and when it stops. */
function LocalSettings({ spec, onSave }: { spec: LocalSpec; onSave: (spec: LocalSpec) => void }) {
  const intl = useIntl();
  const fields = ["memoryMaxMB", "cpuPercent", "threads", "contextLength", "idleMinutes"] as const;
  const [values, setValues] = useState<Record<(typeof fields)[number], string>>(() => ({
    memoryMaxMB: spec.memoryMaxMB ? String(spec.memoryMaxMB) : "",
    cpuPercent: spec.cpuPercent ? String(spec.cpuPercent) : "",
    threads: spec.threads ? String(spec.threads) : "",
    contextLength: spec.contextLength ? String(spec.contextLength) : "",
    idleMinutes: spec.idleMinutes ? String(spec.idleMinutes) : "",
  }));
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const next: LocalSpec = spec.model ? { model: spec.model } : {};
    for (const f of fields) {
      const n = Number.parseInt(values[f], 10);
      if (Number.isFinite(n) && n > 0) {
        next[f] = n;
      }
    }
    onSave(next);
  };
  return (
    <Form className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3" onSubmit={submit}>
      {fields.map((f) => (
        // The help takes what a row has to spare, so the row's inputs line up
        // under help of one line or two.
        <Field
          key={f}
          className="[&>p:first-of-type]:flex-1"
          label={intl.formatMessage(m("ai.local.field"), { field: f })}
          description={intl.formatMessage(m("ai.local.fieldHelp"), { field: f })}
        >
          <Input
            inputMode="numeric"
            value={values[f]}
            placeholder={intl.formatMessage(m("ai.local.auto"))}
            onChange={(e) => setValues((v) => ({ ...v, [f]: e.target.value }))}
          />
        </Field>
      ))}
      <div className="flex items-end">
        <Button type="submit" variant="outline">
          {intl.formatMessage(m("ai.local.save"))}
        </Button>
      </div>
    </Form>
  );
}

const emptyCustom = {
  name: "",
  title: "",
  url: "",
  sha256: "",
  sizeBytes: "",
  size: "small" as SizeClass,
  license: "",
};

/** A model that isn't in the catalog, by the address of its file, its checksum and size. */
function CustomModel({ onAdd }: { onAdd: (spec: ModelSpec) => void }) {
  const intl = useIntl();
  const [draft, setDraft] = useState(emptyCustom);
  const set = (k: keyof typeof emptyCustom, v: string) => setDraft((d) => ({ ...d, [k]: v }));
  const submit = (e: FormEvent) => {
    e.preventDefault();
    onAdd({
      name: draft.name.trim(),
      url: draft.url.trim(),
      sha256: draft.sha256.trim().toLowerCase(),
      sizeBytes: Number.parseInt(draft.sizeBytes, 10) || 0,
      size: draft.size,
      ...(draft.title.trim() ? { title: draft.title.trim() } : {}),
      ...(draft.license.trim() ? { license: draft.license.trim() } : {}),
    });
  };
  return (
    <Form className="grid gap-3 sm:grid-cols-2" onSubmit={submit}>
      <Field label={intl.formatMessage(m("ai.custom.name"))}>
        <Input value={draft.name} required onChange={(e) => set("name", e.target.value)} />
      </Field>
      <Field label={intl.formatMessage(m("ai.custom.title"))}>
        <Input value={draft.title} onChange={(e) => set("title", e.target.value)} />
      </Field>
      <Field label={intl.formatMessage(m("ai.custom.url"))} className="sm:col-span-2">
        <Input type="url" value={draft.url} required onChange={(e) => set("url", e.target.value)} />
      </Field>
      <Field label={intl.formatMessage(m("ai.custom.sha256"))} className="sm:col-span-2">
        <Input
          value={draft.sha256}
          required
          className="font-mono"
          onChange={(e) => set("sha256", e.target.value)}
        />
      </Field>
      <Field label={intl.formatMessage(m("ai.custom.sizeBytes"))}>
        <Input
          inputMode="numeric"
          value={draft.sizeBytes}
          required
          onChange={(e) => set("sizeBytes", e.target.value)}
        />
      </Field>
      <Field label={intl.formatMessage(m("ai.custom.size"))}>
        <Select value={draft.size} onValueChange={(v) => set("size", v)}>
          <SelectTrigger>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {sizes.map((s) => (
              <SelectItem key={s} value={s}>
                {intl.formatMessage(m("ai.models.size"), { size: s })}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </Field>
      <Field label={intl.formatMessage(m("ai.custom.license"))}>
        <Input value={draft.license} onChange={(e) => set("license", e.target.value)} />
      </Field>
      <div className="flex items-end">
        <Button type="submit">{intl.formatMessage(m("ai.custom.add"))}</Button>
      </div>
    </Form>
  );
}

function Models() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const change = useAiChange();
  const status = useStatus();
  const models = useTyped<ModelSpec, ModelStatus>(kindNames.model);
  const locals = useTyped<LocalSpec, LocalStatus>(kindNames.local);
  const [accepted, setAccepted] = useState<Record<string, boolean>>({});
  // Catalogs are only fetched while the marketplace is on, and the models
  // are read again as a catalog changes, such as once it's fetched.
  const marketplaceOn = isOn(useModuleStates(), "marketplace");
  useResourceUpdates(["core.catalog"], [["ai", "catalog-models"]]);
  const catalog = useQuery({
    queryKey: ["ai", "catalog-models"],
    queryFn: async () =>
      (await unwrap(api.GET("/api/v1/catalog/items", { params: { query: { kind: "model" } } })))
        .items ?? [],
  });
  // Each model's recipe says its size class, parameters and context length.
  const details = useQueries({
    queries: (catalog.data ?? []).map((item) => ({
      queryKey: ["ai", "catalog-model", item.catalog, item.id],
      queryFn: () =>
        unwrap(
          api.GET("/api/v1/catalog/items/{catalog}/{item}", {
            params: { path: { catalog: item.catalog, item: item.id } },
          }),
        ),
      staleTime: 300_000,
    })),
  });
  const recipeModels = new Map<string, RecipeModel>();
  details.forEach((d, i) => {
    const item = catalog.data?.[i];
    const model = (d.data?.recipe as { model?: RecipeModel } | undefined)?.model;
    if (item && model) {
      recipeModels.set(`${item.catalog}/${item.id}`, model);
    }
  });
  const local = locals.items[0];
  // The service's model by its title, which its status names by file
  // until it has run.
  const localModel = models.items.find((x) => x.id === local?.spec.model);
  const localTitle =
    localModel?.spec.title || localModel?.spec.name || local?.status?.model || local?.spec.model;
  const memoryMB = status.data?.memoryMB ?? 0;
  const best = recommendedItem(
    catalog.data ?? [],
    status.data?.recommended,
    (item) => recipeModels.get(`${item.catalog}/${item.id}`)?.size,
  );
  const have = new Set(models.items.map((x) => x.spec.name));
  // A model still downloading is had, but not yet downloaded.
  const downloading = new Set(
    models.items.filter((x) => !x.status?.verified).map((x) => x.spec.name),
  );

  const turnOnMarketplace = () =>
    change.launch({
      title: intl.formatMessage(m("ai.catalog.turnOnMarketplace")),
      send: (options) =>
        unwrap(
          api.POST("/api/v1/modules/{id}/actions/turn_on", {
            params: { path: { id: "marketplace" }, ...keyed(options) },
          }),
        ) as Promise<ChangeSet>,
    });
  const download = (item: CatalogItem) =>
    change.launch({
      title: intl.formatMessage(m("ai.models.downloadTitle"), { name: item.name }),
      send: (options) =>
        unwrap(
          api.POST("/api/v1/catalog/install", {
            params: keyed(options),
            body: {
              catalog: item.catalog,
              item: item.id,
              scope: { level: "server" },
              ...(item.licenseClass !== "open-source" ? { acceptLicense: true } : {}),
            },
          }),
        ) as Promise<ChangeSet>,
    });
  const use = (model: Model) => {
    const kind = locals.kind;
    if (!kind) {
      return;
    }
    change.launch({
      title: intl.formatMessage(m("ai.models.useTitle"), {
        name: model.spec.title || model.spec.name,
      }),
      send: (options) =>
        local
          ? updateResource(
              api,
              kind,
              local.id,
              { spec: { ...local.spec, model: model.id }, revision: local.resource.revision },
              options,
            )
          : createResource(
              api,
              kind,
              { spec: { model: model.id }, scope: { level: "server" } },
              options,
            ),
    });
  };
  const speed = (model: Model) => {
    const kind = models.kind;
    if (!kind) {
      return;
    }
    change.launch({
      title: intl.formatMessage(m("ai.models.speedTitle"), {
        name: model.spec.title || model.spec.name,
      }),
      keep: true,
      send: (options) => runAction(api, kind, model.id, "speed_test", undefined, options),
    });
  };
  const remove = (model: Model) => {
    const kind = models.kind;
    if (!kind) {
      return;
    }
    change.launch({
      title: intl.formatMessage(m("ai.models.deleteTitle"), {
        name: model.spec.title || model.spec.name,
      }),
      confirmText: model.spec.name,
      send: (options) => deleteResource(api, kind, model.id, model.resource.revision, options),
    });
  };

  return (
    <Gate
      pending={models.pending || locals.pending}
      error={models.error ?? locals.error}
      failed={intl.formatMessage(m("ai.models.failed"))}
      onRetry={() => {
        void models.refetch();
        void locals.refetch();
      }}
    >
      <div className="mx-auto flex max-w-5xl flex-col gap-8">
        <ScreenHeader
          title={intl.formatMessage(m("ai.models.title"))}
          description={intl.formatMessage(m("ai.models.description"))}
          back={{ to: "/ai", label: intl.formatMessage(m("ai.overview.title")) }}
        />
        <Section
          title={intl.formatMessage(m("ai.local.title"))}
          description={
            local?.status?.message
              ? codedText(intl, local.status)
              : !local
                ? intl.formatMessage(m("ai.local.none"))
                : local.status?.phase === "ready"
                  ? undefined
                  : intl.formatMessage(m("ai.local.settingUp"))
          }
          actions={
            local && allowed("ai.local.delete") && locals.kind ? (
              <Button
                variant="outline"
                onClick={() => {
                  const kind = locals.kind;
                  if (!kind) {
                    return;
                  }
                  change.launch({
                    title: intl.formatMessage(m("ai.local.off")),
                    send: (options) =>
                      deleteResource(api, kind, local.id, local.resource.revision, options),
                  });
                }}
              >
                {intl.formatMessage(m("ai.local.off"))}
              </Button>
            ) : null
          }
        >
          {local ? (
            <div className="flex flex-col gap-3 rounded-md border border-border p-3">
              <StatusDot
                status={phaseStatus(local.status?.phase)}
                label={
                  local.status?.version
                    ? intl.formatMessage(m("ai.local.state"), {
                        model: localTitle,
                        version: local.status.version,
                      })
                    : intl.formatMessage(m("ai.local.settingUpModel"), { model: localTitle })
                }
              />
              {allowed("ai.local.update") && locals.kind ? (
                <LocalSettings
                  key={local.resource.revision}
                  spec={local.spec}
                  onSave={(spec) => {
                    const kind = locals.kind;
                    if (!kind) {
                      return;
                    }
                    change.launch({
                      title: intl.formatMessage(m("ai.local.change")),
                      send: (options) =>
                        updateResource(
                          api,
                          kind,
                          local.id,
                          { spec, revision: local.resource.revision },
                          options,
                        ),
                    });
                  }}
                />
              ) : null}
            </div>
          ) : null}
        </Section>
        <Section title={intl.formatMessage(m("ai.models.downloaded"))}>
          {models.items.length === 0 ? (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("ai.models.noneYet"))}
            </p>
          ) : (
            <ul className="flex flex-col divide-y divide-border rounded-md border border-border">
              {models.items.map((model) => (
                <ModelRow
                  key={model.id}
                  model={model}
                  inUse={local?.spec.model === model.id}
                  onUse={() => use(model)}
                  onSpeed={() => speed(model)}
                  onDelete={() => remove(model)}
                />
              ))}
            </ul>
          )}
        </Section>
        <Section
          title={intl.formatMessage(m("ai.catalog.title"))}
          description={
            memoryMB > 0
              ? intl.formatMessage(m("ai.catalog.memory"), {
                  memory: formatBytes(intl, memoryMB * 1024 * 1024, { binary: true }),
                  size: status.data?.recommended ?? "none",
                })
              : intl.formatMessage(m("ai.catalog.description"))
          }
        >
          {catalog.isError ? (
            <Alert tone="danger" title={intl.formatMessage(m("ai.catalog.failed"))} />
          ) : null}
          {catalog.isSuccess && catalog.data.length === 0 && !marketplaceOn ? (
            <Alert
              tone="info"
              title={intl.formatMessage(m("ai.catalog.marketplaceOff"))}
              actions={
                allowed("core.module.turn_on") ? (
                  <Button size="sm" onClick={turnOnMarketplace}>
                    {intl.formatMessage(m("ai.catalog.turnOnMarketplace"))}
                  </Button>
                ) : undefined
              }
            >
              {intl.formatMessage(m("ai.catalog.marketplaceOffHelp"))}
            </Alert>
          ) : catalog.isSuccess && catalog.data.length === 0 ? (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("ai.catalog.empty"))}
            </p>
          ) : null}
          <ul className="grid gap-3 md:grid-cols-2">
            {(catalog.data ?? []).map((item) => {
              const need = item.requires?.memoryMB ?? 0;
              const tooBig = memoryMB > 0 && need > memoryMB;
              const free = item.licenseClass === "open-source";
              const key = `${item.catalog}/${item.id}`;
              const facts = recipeModels.get(key);
              return (
                <li key={key} className="flex flex-col gap-2 rounded-md border border-border p-3">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="font-medium">{item.name}</span>
                    {best?.id === item.id && best.catalog === item.catalog ? (
                      <Badge variant="success">
                        {intl.formatMessage(m("ai.catalog.recommended"))}
                      </Badge>
                    ) : null}
                    {tooBig ? (
                      <Badge variant="warning">{intl.formatMessage(m("ai.catalog.tooBig"))}</Badge>
                    ) : null}
                    {!free ? (
                      <Badge variant="outline">
                        {intl.formatMessage(m("ai.catalog.license"), {
                          license: item.licenseClass.replace(/-/g, "_"),
                        })}
                      </Badge>
                    ) : null}
                  </div>
                  <p className="text-muted-foreground text-sm">{item.summary}</p>
                  {facts ? (
                    <p className="text-muted-foreground text-xs">
                      {intl.formatMessage(m("ai.catalog.model"), {
                        size: facts.size ?? "other",
                        parameters: facts.parameters ?? "-",
                        quantization: facts.quantization ?? "-",
                        context: intl.formatNumber(facts.contextLength ?? 0),
                      })}
                    </p>
                  ) : null}
                  {need > 0 ? (
                    <p className="text-muted-foreground text-xs">
                      {intl.formatMessage(m("ai.catalog.needs"), {
                        memory: formatBytes(intl, need * 1024 * 1024, { binary: true }),
                      })}
                    </p>
                  ) : null}
                  {!free ? (
                    <div className="flex items-center gap-2">
                      <Checkbox
                        id={`accept-${key}`}
                        checked={accepted[key] ?? false}
                        onCheckedChange={(v) => setAccepted((a) => ({ ...a, [key]: v === true }))}
                      />
                      <Label htmlFor={`accept-${key}`} className="text-sm">
                        {intl.formatMessage(m("ai.catalog.accept"))}
                      </Label>
                    </div>
                  ) : null}
                  {allowed("ai.model.create") ? (
                    <Button
                      size="sm"
                      className="w-fit"
                      disabled={have.has(item.id) || (!free && !accepted[key])}
                      onClick={() => download(item)}
                    >
                      {downloading.has(item.id)
                        ? intl.formatMessage(m("ai.catalog.downloading"))
                        : have.has(item.id)
                          ? intl.formatMessage(m("ai.catalog.have"))
                          : intl.formatMessage(m("ai.catalog.download"))}
                    </Button>
                  ) : null}
                </li>
              );
            })}
          </ul>
        </Section>
        {allowed("ai.model.create") && models.kind ? (
          <Section
            title={intl.formatMessage(m("ai.custom.heading"))}
            description={intl.formatMessage(m("ai.custom.description"))}
          >
            <CustomModel
              onAdd={(spec) => {
                const kind = models.kind;
                if (!kind) {
                  return;
                }
                change.launch({
                  title: intl.formatMessage(m("ai.models.downloadTitle"), {
                    name: spec.title ?? spec.name,
                  }),
                  send: (options) =>
                    createResource(api, kind, { spec, scope: { level: "server" } }, options),
                });
              }}
            />
          </Section>
        ) : null}
        {change.dialog}
      </div>
    </Gate>
  );
}

export default function AiModels() {
  return (
    <AiScreen>
      <Models />
    </AiScreen>
  );
}
