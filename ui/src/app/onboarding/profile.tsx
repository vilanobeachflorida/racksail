import { useQuery } from "@tanstack/react-query";
import { useId, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { Alert, Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { ApiError, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { codedText } from "@/lib/coded";
import { selectKey } from "@/lib/i18n";
import { useModules } from "../modules";
import { ChangeDialog, useChangeFlow } from "../settings/change-flow";
import { onboardingMessages as m } from "./messages";
import type { StepProps } from "./step";

type Profile = Schemas["Profile"];

/**
 * Choosing which modules the server runs, from the profiles that bundle
 * them; the change is previewed before it applies, like every change.
 */
export default function ProfileStep({ onDone }: StepProps) {
  const intl = useIntl();
  const api = useApi();
  const id = useId();
  const modules = useModules();
  // A module the panel has no screens for, such as an add-on's, is shown by its id.
  const moduleName = (module: string) => {
    const shown = modules.find((s) => s.id === module);
    return shown ? intl.formatMessage(shown.name) : <span translate="no">{module}</span>;
  };
  const flow = useChangeFlow({ onApplied: onDone });
  const [chosen, setChosen] = useState<Profile["id"] | "">("");
  const [skipped, setSkipped] = useState<Schemas["ProfileChange"]["skipped"]>(null);
  const profiles = useQuery({
    queryKey: ["modules", "profiles"],
    queryFn: () => unwrap(api.GET("/api/v1/modules/profiles")),
  });
  if (profiles.isPending) {
    return <Skeleton className="h-48 w-full" />;
  }
  if (profiles.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m.profilesFailed)}
        error={profiles.error}
        onRetry={() => void profiles.refetch()}
      />
    );
  }
  const apply = () =>
    flow.preview(async (dryRun) => {
      try {
        const out = await unwrap(
          api.POST("/api/v1/modules/profiles/{profile}", {
            params: { path: { profile: chosen as Profile["id"] }, query: { dryRun } },
          }),
        );
        setSkipped(out.skipped ?? null);
        return out.changeSet;
      } catch (error) {
        // A profile whose modules are all on already, as Minimal's are on
        // a new server, has nothing to preview: choosing it is the step.
        if (dryRun && error instanceof ApiError && error.code === "modules.nothing_to_turn_on") {
          onDone();
          return null;
        }
        throw error;
      }
    });
  return (
    <div className="flex flex-col gap-4">
      <RadioGroup
        value={chosen}
        onValueChange={(v) => setChosen(v as Profile["id"])}
        aria-label={intl.formatMessage(m.profilesLabel)}
        className="gap-3"
      >
        {(profiles.data.profiles ?? []).map((p) => (
          <label
            key={p.id}
            htmlFor={`${id}-${p.id}`}
            className="flex cursor-pointer gap-3 rounded-lg border p-3 has-[[data-state=checked]]:border-primary"
          >
            <RadioGroupItem id={`${id}-${p.id}`} value={p.id} className="mt-1" />
            <span className="flex flex-col gap-1">
              <span className="font-medium">
                {intl.formatMessage(m.profileName, { profile: selectKey(p.id), name: p.name })}
              </span>
              <span className="text-muted-foreground text-sm">
                {intl.formatMessage(m.profileDescription, {
                  profile: selectKey(p.id),
                  description: p.description,
                })}
              </span>
              <span className="flex flex-wrap gap-1">
                {(p.modules ?? []).map((module) => (
                  <Badge key={module} variant="outline">
                    {moduleName(module)}
                  </Badge>
                ))}
              </span>
            </span>
          </label>
        ))}
      </RadioGroup>
      {skipped && skipped.length > 0 ? (
        <Alert tone="info" title={intl.formatMessage(m.profileSkipped)}>
          <ul className="list-disc ps-4">
            {skipped.map((s) => (
              <li key={s.module}>
                {intl.formatMessage(m.profileSkippedItem, {
                  module: moduleName(s.module),
                  reason: codedText(intl, { code: s.code, message: s.reason, params: s.params }),
                })}
              </li>
            ))}
          </ul>
        </Alert>
      ) : null}
      <div>
        <Button disabled={chosen === ""} busy={flow.busy} onClick={() => void apply()}>
          {intl.formatMessage(m.profileApply)}
        </Button>
      </div>
      <ChangeDialog flow={flow} />
    </div>
  );
}
