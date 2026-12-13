import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useId, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Checkbox, RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { Alert, Badge } from "@/design/components/ui/display";
import { Label } from "@/design/components/ui/field";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { isOn, useModuleStates, usePermission } from "../modules";
import { ChangeDialog, useChangeFlow } from "../settings/change-flow";
import { useResourceUpdates } from "../settings/live";
import { suggestModel } from "./api";
import { onboardingMessages as m } from "./messages";
import type { StepProps } from "./step";

type Item = Schemas["ListedItem"];

/**
 * The assistant: turning its module on, then a local model to download,
 * the one the server's memory suits chosen to begin with. Without a local
 * model, the step leads to the assistant's providers and the catalogs, or
 * to the marketplace, without which no catalog is fetched, and goes on
 * once a provider is connected.
 */
export default function AssistantStep({ wizard, onDone }: StepProps) {
  const intl = useIntl();
  const api = useApi();
  const f = useFormat();
  const id = useId();
  const states = useModuleStates();
  const allowed = usePermission();
  const on = isOn(states, "ai");
  const turnOn = useChangeFlow();
  const turnOnMarketplace = useChangeFlow();
  const download = useChangeFlow({ onApplied: onDone });
  const marketplaceOn = isOn(states, "marketplace");
  // Catalogs are fetched once the marketplace is on, so the models are
  // read again as a catalog changes.
  useResourceUpdates(["core.catalog"], [["catalog", "items", "model"]]);
  const models = useQuery({
    queryKey: ["catalog", "items", "model"],
    queryFn: () =>
      unwrap(api.GET("/api/v1/catalog/items", { params: { query: { kind: "model" } } })),
  });
  const providers = useQuery({
    queryKey: ["setup", "ai-providers"],
    enabled: on && allowed("ai.provider.read"),
    queryFn: () => unwrap(api.GET("/api/v1/ai/providers", { params: { query: { limit: 10 } } })),
  });
  const connected = (providers.data?.items ?? []).filter((p) => !p.deletedAt && !p.spec.disabled);
  // Where the assistant gets a model besides a local one: a provider, or
  // a catalog that offers models.
  const providersLink =
    on && allowed("ai.provider.create") ? (
      <Button key="providers" asChild variant="outline" size="sm">
        <Link to="/ai/providers">{intl.formatMessage(m.assistantProviders)}</Link>
      </Button>
    ) : null;
  const catalogsLink =
    isOn(states, "marketplace") && allowed("core.catalog.read") ? (
      <Button key="catalogs" asChild variant="outline" size="sm">
        <Link to="/marketplace/catalogs">{intl.formatMessage(m.assistantCatalogs)}</Link>
      </Button>
    ) : null;
  const memory = wizard.server.memoryBytes ?? 0;
  const lowMemory = !wizard.server.modelSize;
  const items = models.data?.items ?? [];
  const suggested = suggestModel(items, memory);
  const [chosen, setChosen] = useState<string | null>(null);
  const [accepted, setAccepted] = useState(false);
  const pick = items.find((i) => key(i) === (chosen ?? (suggested ? key(suggested) : "")));
  const memoryMB = memory / (1 << 20);
  const install = (item: Item) =>
    download.preview(
      (dryRun) =>
        unwrap(
          api.POST("/api/v1/catalog/install", {
            params: { query: { dryRun } },
            body: {
              catalog: item.catalog,
              item: item.id,
              scope: { level: "server" },
              acceptLicense: accepted,
            },
          }),
        ),
      { resend: true },
    );
  return (
    <div className="flex flex-col gap-4">
      <p className="text-sm">
        {wizard.server.modelSize
          ? intl.formatMessage(m.assistantMemory, {
              memory: f.bytes(memory, { binary: true }),
              size: wizard.server.modelSize,
            })
          : intl.formatMessage(m.assistantLowMemory, { memory: f.bytes(memory, { binary: true }) })}
      </p>
      {lowMemory && providersLink && items.length > 0 ? <div>{providersLink}</div> : null}
      {on && connected.length > 0 ? (
        <Alert
          tone="success"
          title={intl.formatMessage(m.assistantConnected, {
            providers: intl.formatList(connected.map((p) => p.spec.name)),
          })}
          actions={<Button onClick={onDone}>{intl.formatMessage(m.continue)}</Button>}
        >
          {intl.formatMessage(m.assistantConnectedHelp)}
        </Alert>
      ) : null}
      {!on ? (
        <div className="flex flex-col items-start gap-2">
          <p className="text-muted-foreground text-sm">{intl.formatMessage(m.assistantOff)}</p>
          <Button
            busy={turnOn.busy}
            onClick={() =>
              void turnOn.preview((dryRun) =>
                unwrap(
                  api.POST("/api/v1/modules/{id}/actions/turn_on", {
                    params: { path: { id: "ai" }, query: { dryRun } },
                  }),
                ),
              )
            }
          >
            {intl.formatMessage(m.assistantTurnOn)}
          </Button>
        </div>
      ) : models.isPending ? (
        <Skeleton className="h-32 w-full" />
      ) : models.isError ? (
        <ErrorState
          title={intl.formatMessage(m.assistantModelsFailed)}
          error={models.error}
          onRetry={() => void models.refetch()}
        />
      ) : items.length === 0 && !marketplaceOn ? (
        <Alert
          tone="info"
          title={intl.formatMessage(m.assistantMarketplaceOff)}
          actions={
            <>
              {allowed("core.module.turn_on") ? (
                <Button
                  size="sm"
                  busy={turnOnMarketplace.busy}
                  onClick={() =>
                    void turnOnMarketplace.preview((dryRun) =>
                      unwrap(
                        api.POST("/api/v1/modules/{id}/actions/turn_on", {
                          params: { path: { id: "marketplace" }, query: { dryRun } },
                        }),
                      ),
                    )
                  }
                >
                  {intl.formatMessage(m.assistantTurnOnMarketplace)}
                </Button>
              ) : null}
              {providersLink}
            </>
          }
        >
          {intl.formatMessage(m.assistantMarketplaceOffHelp)}
        </Alert>
      ) : items.length === 0 ? (
        <Alert
          tone="info"
          title={intl.formatMessage(m.assistantNoModels)}
          actions={
            providersLink || catalogsLink ? (
              <>
                {providersLink}
                {catalogsLink}
              </>
            ) : undefined
          }
        >
          {intl.formatMessage(m.assistantNoModelsHelp)}
        </Alert>
      ) : (
        <>
          <RadioGroup
            value={pick ? key(pick) : ""}
            onValueChange={setChosen}
            aria-label={intl.formatMessage(m.assistantModels)}
            className="gap-2"
          >
            {items.map((item) => {
              const need = item.requires?.memoryMB ?? 0;
              const tooBig = need > memoryMB;
              return (
                <label
                  key={key(item)}
                  htmlFor={`${id}-${key(item)}`}
                  className="flex cursor-pointer gap-3 rounded-lg border p-3 has-[[data-state=checked]]:border-primary has-[:disabled]:cursor-not-allowed has-[:disabled]:opacity-60"
                >
                  <RadioGroupItem
                    id={`${id}-${key(item)}`}
                    value={key(item)}
                    disabled={tooBig}
                    className="mt-1"
                  />
                  <span className="flex flex-col gap-1">
                    <span className="flex flex-wrap items-center gap-2 font-medium">
                      {item.name}
                      {suggested && key(suggested) === key(item) ? (
                        <Badge variant="accent">{intl.formatMessage(m.assistantSuggested)}</Badge>
                      ) : null}
                    </span>
                    <span className="text-muted-foreground text-sm">{item.summary}</span>
                    <span className="text-muted-foreground text-xs">
                      {intl.formatMessage(tooBig ? m.assistantTooBig : m.assistantNeeds, {
                        memory: f.bytes(need * (1 << 20), { binary: true }),
                        license: item.licenseClass,
                      })}
                    </span>
                  </span>
                </label>
              );
            })}
          </RadioGroup>
          {pick ? (
            <div className="flex items-start gap-2">
              <Checkbox
                id={`${id}-license`}
                checked={accepted}
                onCheckedChange={(v) => setAccepted(v === true)}
              />
              <Label htmlFor={`${id}-license`} className="font-normal text-sm">
                {intl.formatMessage(m.assistantLicense, { license: pick.licenseClass })}
              </Label>
            </div>
          ) : null}
          <div>
            <Button
              disabled={!pick || !accepted}
              busy={download.busy}
              onClick={() => (pick ? void install(pick) : undefined)}
            >
              {intl.formatMessage(m.assistantDownload)}
            </Button>
          </div>
        </>
      )}
      <ChangeDialog flow={turnOn} />
      <ChangeDialog flow={turnOnMarketplace} />
      <ChangeDialog flow={download} />
    </div>
  );
}

const key = (item: Pick<Item, "catalog" | "id">) => `${item.catalog}/${item.id}`;
