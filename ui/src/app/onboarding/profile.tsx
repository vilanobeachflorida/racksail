import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useId, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { Alert, Badge, Progress } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { ApiError, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { streams } from "@/lib/api/operations";
import { type ChangeSet, type Job, jobDone } from "@/lib/changes";
import { codedText } from "@/lib/coded";
import { selectKey } from "@/lib/i18n";
import { useLiveEvents } from "@/lib/live";
import { useModules } from "../modules";
import { getJob } from "../screens/jobs/follow";
import { ChangeDialog, useChangeFlow } from "../settings/change-flow";
import { onboardingMessages as m } from "./messages";
import type { StepProps } from "./step";

type Profile = Schemas["Profile"];

/**
 * A job as it runs, kept current by its stream until it ends and read
 * again while the stream waits for a connection.
 */
function useJob(id: string | undefined) {
  const api = useApi();
  const queryClient = useQueryClient();
  const key = ["jobs", id];
  const job = useQuery({
    queryKey: key,
    queryFn: () => getJob(api, id ?? ""),
    enabled: id !== undefined,
  });
  const running = id !== undefined && job.data !== undefined && !jobDone(job.data.state);
  useLiveEvents<Job>(
    running ? streams.job(id) : null,
    ["job"],
    (event) => queryClient.setQueryData<Job>(key, event.data),
    (reason) => {
      if (reason === "waiting") {
        void queryClient.invalidateQueries({ queryKey: key, exact: true });
      }
    },
  );
  return job;
}

/**
 * Choosing which modules the server runs, from the profiles that bundle
 * them; the change is previewed before it applies, like every change. The
 * step is done once the profile's modules are on, which the steps after it
 * count on, such as the names step asking a DNS server for its name
 * servers, so it follows the job that turns them on and says if it fails.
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
  const [applied, setApplied] = useState<ChangeSet | null>(null);
  const flow = useChangeFlow({
    onApplied: (cs) => {
      if (cs?.job) {
        setApplied(cs);
      } else {
        onDone();
      }
    },
  });
  const job = useJob(applied?.job || undefined);
  const state = job.data?.state;
  const done = useRef(onDone);
  done.current = onDone;
  useEffect(() => {
    if (state === "succeeded") {
      done.current();
    }
  }, [state]);
  const turningOn = applied !== null && !job.isError && (!job.data || !jobDone(job.data.state));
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
  const progress = job.data?.progress;
  const percent =
    progress && progress.total > 0 ? (progress.done / progress.total) * 100 : undefined;
  return (
    <div className="flex flex-col gap-4">
      <RadioGroup
        value={chosen}
        onValueChange={(v) => setChosen(v as Profile["id"])}
        aria-label={intl.formatMessage(m.profilesLabel)}
        disabled={turningOn}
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
      {applied === null ? null : job.isError ? (
        <ErrorState
          title={intl.formatMessage(m.profileProgressFailed)}
          error={job.error}
          onRetry={() => void job.refetch()}
        />
      ) : turningOn ? (
        <div className="flex flex-col gap-1" aria-live="polite">
          <p className="font-medium">{intl.formatMessage(m.profileTurningOn)}</p>
          <Progress value={percent} aria-label={intl.formatMessage(m.profileTurningOn)} />
          {progress?.message ? (
            <p className="text-muted-foreground text-sm">{progress.message}</p>
          ) : null}
        </div>
      ) : state !== "succeeded" ? (
        <Alert tone="danger" title={intl.formatMessage(m.profileFailed)}>
          {job.data?.error ? <p>{codedText(intl, job.data.error)}</p> : null}
          <p>{intl.formatMessage(m.profileFailedHelp)}</p>
        </Alert>
      ) : null}
      <div>
        <Button
          disabled={chosen === "" || turningOn}
          busy={flow.busy || turningOn}
          onClick={() => void apply()}
        >
          {intl.formatMessage(m.profileApply)}
        </Button>
      </div>
      <ChangeDialog flow={flow} />
    </div>
  );
}
