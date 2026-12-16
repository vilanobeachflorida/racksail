import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { Check, Circle, CircleDot, SkipForward } from "lucide-react";
import {
  type ComponentType,
  type LazyExoticComponent,
  lazy,
  Suspense,
  useEffect,
  useRef,
  useState,
} from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { toast } from "@/design/components/ui/toaster";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { cn } from "@/lib/utils";
import { usePermission } from "../modules";
import { ScreenMessages } from "../screens/catalog";
import {
  getWizard,
  nextStep,
  type StepId,
  type StepState,
  saveWizard,
  setupManagePermission,
  stateOf,
  stepsOf,
  type Wizard,
  wizardKey,
} from "./api";
import { onboardingMessages as m } from "./messages";
import type { StepProps } from "./step";

// Each step's code loads when it is shown.
const steps: Record<StepId, LazyExoticComponent<ComponentType<StepProps>>> = {
  data: lazy(() => import("./data")),
  profile: lazy(() => import("./profile")),
  name: lazy(() => import("./name")),
  network: lazy(() => import("./network")),
  assistant: lazy(() => import("./assistant")),
  backups: lazy(() => import("./backups")),
  notifications: lazy(() => import("./notifications")),
  start: lazy(() => import("./start")),
};

function StepMark({ state, current }: { state: StepState; current: boolean }) {
  if (state === "done") {
    return <Check className="size-4 text-success" aria-hidden="true" />;
  }
  if (state === "skipped") {
    return <SkipForward className="size-4 text-muted-foreground" aria-hidden="true" />;
  }
  return current ? (
    <CircleDot className="size-4 text-primary" aria-hidden="true" />
  ) : (
    <Circle className="size-4 text-muted-foreground" aria-hidden="true" />
  );
}

/** The steps, in order, with how far each got; any of them can be opened. */
function Steps({
  wizard,
  current,
  onOpen,
}: {
  wizard: Wizard;
  current: StepId;
  onOpen: (id: StepId) => void;
}) {
  const intl = useIntl();
  return (
    <nav aria-label={intl.formatMessage(m.stepsLabel)}>
      <ol className="flex flex-col gap-1">
        {stepsOf(wizard).map((id) => {
          const state = stateOf(wizard, id);
          return (
            <li key={id}>
              <button
                type="button"
                onClick={() => onOpen(id)}
                aria-current={id === current ? "step" : undefined}
                className={cn(
                  "flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-start text-sm hover:bg-accent focus-visible:focus-ring",
                  id === current && "bg-accent font-medium",
                )}
              >
                <StepMark state={state} current={id === current} />
                <span className="flex-1">{intl.formatMessage(m.stepTitle, { step: id })}</span>
                <span className="sr-only">{intl.formatMessage(m.stepState, { state })}</span>
              </button>
            </li>
          );
        })}
      </ol>
    </nav>
  );
}

function WizardScreen() {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const allowed = usePermission();
  const wizard = useQuery({ queryKey: wizardKey, queryFn: () => getWizard(api) });
  const [opened, setOpened] = useState<StepId | null>(null);
  const save = useMutation({
    mutationFn: (change: Parameters<typeof saveWizard>[1]) => saveWizard(api, change),
    onSuccess: (saved) => queryClient.setQueryData(wizardKey, saved),
    onError: (error) => toast.error(errorMessage(intl, error)),
  });
  const showing = wizard.data ? (opened ?? nextStep(wizard.data)) : null;
  const title = useRef<HTMLHeadingElement>(null);
  const shown = useRef<StepId | null>(null);
  useEffect(() => {
    if (showing === null || shown.current === showing) {
      return;
    }
    const first = shown.current === null;
    shown.current = showing;
    // The step the wizard opens on keeps the page's own focus. Each one
    // after it takes focus to its title, as a new page does, since the
    // button that led there may have gone with the step before.
    if (!first) {
      title.current?.focus();
    }
  }, [showing]);
  if (wizard.isPending) {
    return (
      <div className="mx-auto flex max-w-5xl flex-col gap-4" aria-busy="true">
        <Skeleton className="h-8 w-64" />
        <Skeleton className="h-96 w-full" />
      </div>
    );
  }
  if (wizard.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m.failed)}
        error={wizard.error}
        headingLevel={1}
        onRetry={() => void wizard.refetch()}
      />
    );
  }
  const data = wizard.data;
  const current = opened ?? nextStep(data);
  const canSave = allowed(setupManagePermission);
  const order = stepsOf(data);
  const index = order.indexOf(current);
  const following = order[index + 1];
  const mark = async (state: StepState) => {
    await save.mutateAsync({ steps: [{ id: current, state }] });
    setOpened(following ?? current);
  };
  const finish = async () => {
    await save.mutateAsync({ finished: true });
    void navigate({ to: "/" });
  };
  const Step = steps[current];
  return (
    <div className="mx-auto flex max-w-5xl flex-col gap-6">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">{intl.formatMessage(m.title)}</h1>
          <p className="text-muted-foreground">{intl.formatMessage(m.description)}</p>
        </div>
        <Button variant="ghost" onClick={() => void navigate({ to: "/" })}>
          {intl.formatMessage(m.later)}
        </Button>
      </div>
      {data.restore ? (
        <Alert
          tone={data.restore.error ? "danger" : "info"}
          title={intl.formatMessage(data.restore.error ? m.restoreFailed : m.restoreWaiting)}
        >
          {data.restore.error ? data.restore.error : intl.formatMessage(m.restoreWaitingHelp)}
        </Alert>
      ) : null}
      <div className="grid gap-6 md:grid-cols-[14rem_1fr]">
        <Steps wizard={data} current={current} onOpen={setOpened} />
        <Card>
          <CardHeader>
            <CardTitle ref={title} tabIndex={-1}>
              {intl.formatMessage(m.stepTitle, { step: current })}
            </CardTitle>
            <CardDescription>
              {intl.formatMessage(m.stepDescription, { step: current })}
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-6">
            <Suspense fallback={<Skeleton className="h-48 w-full" />}>
              <Step
                key={current}
                wizard={data}
                onDone={() => void mark("done").catch(() => {})}
                onFinish={() => void finish().catch(() => {})}
              />
            </Suspense>
            <div className="flex flex-wrap justify-between gap-2 border-t pt-4">
              <Button
                variant="outline"
                disabled={index === 0}
                onClick={() => setOpened(order[index - 1] ?? current)}
              >
                {intl.formatMessage(m.back)}
              </Button>
              {current !== "start" && canSave ? (
                <Button
                  variant="ghost"
                  busy={save.isPending}
                  onClick={() => void mark("skipped").catch(() => {})}
                >
                  {intl.formatMessage(m.skip)}
                </Button>
              ) : null}
            </div>
          </CardContent>
        </Card>
      </div>
    </div>
  );
}

/**
 * The setup wizard, which the first visit after installing opens and the
 * home screen offers until it's finished: a profile of modules, the
 * server's names with live checks, its addresses, mail and reverse DNS,
 * the assistant, backups with their key, a notification channel, then a
 * first thing to set up for each module that is on. On a server that runs
 * from a USB stick a place for its own data comes first.
 */
export default function SetupWizard() {
  return (
    <ScreenMessages catalog="wizard">
      <WizardScreen />
    </ScreenMessages>
  );
}
