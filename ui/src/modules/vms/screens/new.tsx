import { useNavigate, useSearch } from "@tanstack/react-router";
import { Check } from "lucide-react";
import { useMemo, useRef, useState } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { useShowOnScreen } from "@/app/contributions";
import { submitChanges } from "@/app/screens/changes/api";
import { createResource } from "@/app/screens/resources/api";
import { newResourceID } from "@/app/screens/resources/ids";
import type { Kind } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { Alert } from "@/design/components/ui/display";
import { ApiError, type Problem } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessageId } from "@/lib/errors";
import { cn } from "@/lib/utils";
import {
  asMachine,
  asTemplate,
  type MachineSpec,
  machinePath,
  type Owner,
  templateKind,
  useHomeOwner,
} from "../api";
import { useChange } from "../change";
import { m } from "../m";
import { VmsScreen } from "../shared";
import { templateFromSpec } from "../wizard";
import { HardwareStep } from "../wizard/hardware";
import { ReviewStep } from "../wizard/review";
import { SetupStep } from "../wizard/setup";
import { type Origin, StartStep } from "../wizard/start";

type FieldProblem = NonNullable<Problem["errors"]>[number];

const steps = ["start", "hardware", "setup", "review"] as const;
export type Step = (typeof steps)[number];

/** What the wizard has so far: the machine's settings, whose it is, and what it was started from. */
export interface Draft {
  spec: MachineSpec;
  owner: Owner;
  origin: Origin;
}

/** Whether the machine is set up by cloud-init, which the set-up step is for. */
export function setsUp(spec: MachineSpec): boolean {
  return spec.source.type === "image";
}

/** A problem the panel found, said in the person's language when the catalogs have its code. */
export function problemText(intl: IntlShape, p: FieldProblem): string {
  const id = errorMessageId(p.code);
  if (Object.hasOwn(intl.messages, id)) {
    const values: Record<string, string> = {};
    for (const [k, v] of Object.entries(p.params ?? {})) {
      values[k] = typeof v === "string" ? v : JSON.stringify(v);
    }
    return intl.formatMessage({ id }, values);
  }
  return p.message;
}

/** The step a problem with a field of the change is about. */
export function stepOf(location: string): Step {
  if (/^changes\[1\]\./.test(location)) {
    return "review";
  }
  const field = location.replace(/^(changes\[\d+\]\.)?spec\./, "");
  if (field.startsWith("cloudInit")) {
    return "setup";
  }
  if (field.startsWith("source")) {
    return "start";
  }
  return "hardware";
}

/** The problems of a refused change by field, without what locates them in the request. */
export function placeProblems(error: unknown): FieldProblem[] {
  if (!(error instanceof ApiError)) {
    return [];
  }
  return (error.problem.errors ?? []).map((p) => ({
    ...p,
    location: (p.location ?? "").replace(/^body\./, ""),
  }));
}

function Stepper({ current, shown }: { current: Step; shown: readonly Step[] }) {
  const intl = useIntl();
  const at = shown.indexOf(current);
  return (
    <ol
      className="flex flex-wrap items-center gap-x-4 gap-y-2"
      aria-label={intl.formatMessage(m("vms.wizard.steps"))}
    >
      {shown.map((step, i) => (
        <li
          key={step}
          aria-current={step === current ? "step" : undefined}
          className={cn(
            "flex items-center gap-2 text-sm",
            step === current ? "font-medium text-foreground" : "text-muted-foreground",
          )}
        >
          <span
            className={cn(
              "flex size-6 items-center justify-center rounded-full border text-xs",
              i < at
                ? "border-primary bg-primary text-primary-foreground"
                : step === current
                  ? "border-primary text-foreground"
                  : "border-border",
            )}
            aria-hidden="true"
          >
            {i < at ? <Check className="size-3" /> : intl.formatNumber(i + 1)}
          </span>
          {intl.formatMessage(m(`vms.wizard.step.${step}`))}
        </li>
      ))}
    </ol>
  );
}

function Wizard({ kind, isoKind, kinds }: { kind: Kind; isoKind: Kind; kinds: readonly Kind[] }) {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const home = useHomeOwner();
  const search = useSearch({ strict: false }) as {
    from?: unknown;
    clone?: unknown;
    template?: unknown;
  };
  const machines = useResourceList(kind);
  const tplKind = kinds.find((k) => k.name === templateKind);
  const templates = useResourceList(tplKind);
  const change = useChange();
  const [step, setStep] = useState<Step>("start");
  const [draft, setDraft] = useState<Draft | null>(null);
  const [problems, setProblems] = useState<FieldProblem[]>([]);
  const [template, setTemplate] = useState<{ save: boolean; name: string }>({
    save: false,
    name: "",
  });
  // The machine's ID, chosen up front so a template made with it can follow.
  const [id] = useState(() => newResourceID(kind.prefix));
  useShowOnScreen({ kind: kind.name });
  const all = useMemo(() => (machines.data?.items ?? []).map(asMachine), [machines.data]);
  const taken = useMemo(() => new Set(all.map((x) => x.spec.name)), [all]);
  const shown = steps.filter((s) => s !== "setup" || (draft && setsUp(draft.spec)));
  const top = useRef<HTMLElement>(null);
  const go = (next: Step) => {
    setStep(next);
    // Each step starts at the top, under the steps.
    top.current?.scrollIntoView({ block: "start" });
  };
  const at = shown.indexOf(step);
  const back = at > 0 ? () => go(shown[at - 1] ?? "start") : undefined;
  const forward = () => go(shown[at + 1] ?? "review");

  const create = () => {
    if (!draft) {
      return;
    }
    const { spec, owner } = draft;
    const scope =
      owner.level === "account" && owner.id
        ? { level: "account" as const, id: owner.id }
        : { level: "server" as const };
    setProblems([]);
    change.start(
      {
        title: intl.formatMessage(m("vms.wizard.reviewTitle"), { name: spec.name }),
        description: intl.formatMessage(m("vms.wizard.reviewHelp")),
        onApplied: () => void navigate({ to: machinePath(id) }),
        onRefused: (error) => {
          const placed = placeProblems(error);
          if (placed.length === 0) {
            return false;
          }
          setProblems(placed);
          const first = placed[0];
          go(first ? stepOf(first.location ?? "") : "review");
          return true;
        },
      },
      (options) =>
        template.save && tplKind
          ? submitChanges(
              api,
              {
                title: intl.formatMessage(m("vms.wizard.changeTitle"), { name: spec.name }),
                changes: [
                  { op: "create", kind: kind.name, id, scope, spec },
                  {
                    op: "create",
                    kind: tplKind.name,
                    scope,
                    spec: templateFromSpec(spec, template.name.trim(), spec.description),
                  },
                ],
              },
              options,
            )
          : createResource(api, kind, { spec, scope, id }, options),
    );
  };

  const stepProblems = problems.filter((p) => stepOf(p.location ?? "") === step);
  return (
    <div className="mx-auto flex max-w-4xl flex-col gap-6">
      <header ref={top} className="flex scroll-mt-6 flex-col gap-3">
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">{intl.formatMessage(m("vms.wizard.title"))}</h1>
          <p className="max-w-prose text-muted-foreground">
            {intl.formatMessage(m("vms.wizard.description"))}
          </p>
        </div>
        <Stepper current={step} shown={shown} />
      </header>
      {stepProblems.length > 0 ? (
        <Alert tone="danger" title={intl.formatMessage(m("vms.wizard.problems"))}>
          <ul className="flex list-disc flex-col gap-1 ps-4">
            {stepProblems.map((p) => (
              <li key={`${p.location ?? ""}:${p.code}`}>{problemText(intl, p)}</li>
            ))}
          </ul>
        </Alert>
      ) : null}
      {step === "start" ? (
        <StartStep
          machineKind={kind}
          machines={all}
          templates={(templates.data?.items ?? []).map(asTemplate)}
          taken={taken}
          home={home}
          initial={{
            ...(typeof search.from === "string" ? { from: search.from } : {}),
            ...(typeof search.clone === "string" ? { clone: search.clone } : {}),
            ...(typeof search.template === "string" ? { template: search.template } : {}),
          }}
          draft={draft}
          onChosen={(next) => {
            setDraft(next);
            setProblems([]);
            if (!template.name) {
              setTemplate((t) => ({ ...t, name: next.spec.name }));
            }
            go("hardware");
          }}
        />
      ) : null}
      {step === "hardware" && draft ? (
        <HardwareStep
          kinds={kinds}
          isoKind={isoKind}
          draft={draft}
          taken={taken}
          problems={stepProblems}
          onChange={setDraft}
          onBack={back}
          onNext={forward}
        />
      ) : null}
      {step === "setup" && draft ? (
        <SetupStep draft={draft} onChange={setDraft} onBack={back} onNext={forward} />
      ) : null}
      {step === "review" && draft ? (
        <ReviewStep
          kinds={kinds}
          isoKind={isoKind}
          draft={draft}
          template={template}
          canSaveTemplate={tplKind !== undefined}
          templateTaken={(templates.data?.items ?? []).some(
            (t) => asTemplate(t).spec.name.toLowerCase() === template.name.trim().toLowerCase(),
          )}
          onTemplate={setTemplate}
          busy={change.busy}
          onBack={back}
          onCreate={create}
        />
      ) : null}
      {change.dialog}
    </div>
  );
}

/** /vms/machines/new: a new machine, from a template, a copy, an import or a backup. */
export default function NewMachineScreen() {
  return (
    <VmsScreen>
      {(kinds) => <Wizard kind={kinds.machine} isoKind={kinds.iso} kinds={kinds.kinds} />}
    </VmsScreen>
  );
}
