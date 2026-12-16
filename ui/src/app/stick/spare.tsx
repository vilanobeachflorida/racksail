import { Usb } from "lucide-react";
import { useId, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { Alert, Progress } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { type Job, jobDone } from "@/lib/changes";
import { codedText } from "@/lib/coded";
import { useFormat } from "@/lib/format";
import { cn } from "@/lib/utils";
import { useFollowJob } from "../screens/jobs/follow";
import { ChangeDialog, useChangeFlow } from "../settings/change-flow";
import { type SpareChoice, type Stick, useSpares } from "./api";
import { m } from "./messages";

/** What people know a stick by. */
const nameOf = (spare: SpareChoice) => spare.model || spare.id;

function Choice({ id, spare }: { id: string; spare: SpareChoice }) {
  const intl = useIntl();
  const f = useFormat();
  const size = f.bytes(spare.sizeBytes);
  const labels = spare.labels ?? [];
  return (
    <label
      htmlFor={id}
      className={cn(
        "flex gap-3 rounded-lg border p-3 has-[[data-state=checked]]:border-primary",
        spare.usable && "cursor-pointer",
      )}
    >
      <RadioGroupItem id={id} value={spare.id} disabled={!spare.usable} className="mt-1" />
      <span className="flex min-w-0 flex-col gap-1">
        <span className="break-words font-medium" translate="no">
          {nameOf(spare)}
        </span>
        <span className="text-muted-foreground text-sm">
          {labels.length > 0
            ? intl.formatMessage(m("stick.spareHolds"), {
                size,
                labels: intl.formatList(labels, { type: "conjunction" }),
              })
            : size}
        </span>
        {spare.problem ? <span className="text-sm">{codedText(intl, spare.problem)}</span> : null}
      </span>
    </label>
  );
}

/** How the writing goes, and that the stick can be pulled out once it's done. */
function Making({ job }: { job: Job | undefined }) {
  const intl = useIntl();
  if (!job || !jobDone(job.state)) {
    const title = intl.formatMessage(m("stick.spareWorking"));
    return (
      <div className="flex flex-col gap-2" aria-live="polite">
        <p className="font-medium">{title}</p>
        <Progress aria-label={title} />
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("stick.spareWorkingHelp"))}
        </p>
      </div>
    );
  }
  return job.state === "succeeded" ? (
    <Alert tone="success" title={intl.formatMessage(m("stick.spareDone"))}>
      {intl.formatMessage(m("stick.spareDoneHelp"))}
    </Alert>
  ) : (
    <Alert tone="danger" title={intl.formatMessage(m("stick.spareFailed"))}>
      {job.error ? codedText(intl, job.error) : null}
    </Alert>
  );
}

/** Makes a second stick that starts this server, for the day its own one breaks. */
export function SpareStick({ stick }: { stick: Stick }) {
  const intl = useIntl();
  const api = useApi();
  const id = useId();
  const [chosenId, setChosenId] = useState("");
  const [job, setJob] = useState<string>();
  const { job: making } = useFollowJob(job);
  const busy = job !== undefined && !(making && jobDone(making.state));
  const present = stick.status?.present === true;
  const spares = useSpares(present && !busy);
  const flow = useChangeFlow({
    onApplied: (applied) => {
      setChosenId("");
      setJob(applied?.job || undefined);
    },
  });
  const chosen = spares.data?.find((s) => s.id === chosenId && s.usable);
  if (busy) {
    return <Making job={making} />;
  }
  return (
    <>
      {job && making ? <Making job={making} /> : null}
      {!present ? (
        <p className="text-sm">{intl.formatMessage(m("stick.spareAway"))}</p>
      ) : !spares.data ? (
        spares.isError ? (
          <ErrorState
            title={intl.formatMessage(m("stick.sparesFailed"))}
            error={spares.error}
            onRetry={() => void spares.refetch()}
          />
        ) : (
          <Skeleton className="h-24 w-full" />
        )
      ) : spares.data.length === 0 ? (
        <EmptyState
          icon={Usb}
          title={intl.formatMessage(m("stick.sparesNone"))}
          description={intl.formatMessage(m("stick.sparesNoneHelp"))}
        />
      ) : (
        <>
          <div className="flex flex-col gap-1">
            <h3 id={`${id}-label`} className="font-medium">
              {intl.formatMessage(m("stick.spares"))}
            </h3>
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("stick.sparesHelp"))}
            </p>
          </div>
          <RadioGroup
            value={chosen ? chosenId : ""}
            onValueChange={setChosenId}
            aria-labelledby={`${id}-label`}
            className="gap-3"
          >
            {spares.data.map((s) => (
              <Choice key={s.id} id={`${id}-${s.id}`} spare={s} />
            ))}
          </RadioGroup>
          <div>
            <Button
              aria-haspopup="dialog"
              busy={flow.busy}
              disabled={!chosen}
              onClick={() =>
                chosen &&
                void flow.preview(
                  (dryRun) =>
                    unwrap(
                      api.POST("/api/v1/core/usb-stick/{id}/actions/make_spare", {
                        params: { path: { id: stick.id }, query: { dryRun } },
                        body: { stick: chosen.id },
                      }),
                    ),
                  // As storage asks before it erases a disk.
                  { confirmText: nameOf(chosen) },
                )
              }
            >
              {intl.formatMessage(m("stick.spareMake"))}
            </Button>
          </div>
        </>
      )}
      <ChangeDialog flow={flow} />
    </>
  );
}
