import { ArrowRightLeft, CircleAlert, TriangleAlert } from "lucide-react";
import { useId, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { runAction } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Checkbox } from "@/design/components/ui/choice";
import { Alert } from "@/design/components/ui/display";
import { Label } from "@/design/components/ui/field";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import type { ResourceContext } from "@/modules/types";
import {
  type SwitchEngine as Engine,
  type EngineInfo,
  isSQL,
  serverOf,
  switchTargets,
  useCompatibility,
  useDatabaseKinds,
  useEngines,
} from "./api";
import { DatabasesMessages } from "./catalog";
import { engineName, m, useChange } from "./parts";

/**
 * Moves a server to another engine of its family or a newer version: the
 * compatibility check first, what it found, and the switch through the
 * change preview.
 */
function SwitchEngine({ resource }: ResourceContext) {
  const intl = useIntl();
  const engines = useEngines();
  const { spec, status } = serverOf(resource);
  const engine = status.engine || spec.engine;
  const version = status.version || spec.version || "";
  if (!isSQL(engine)) {
    return (
      <EmptyState
        icon={ArrowRightLeft}
        title={intl.formatMessage(m("databases.switch.notSQL"))}
        description={intl.formatMessage(m("databases.switch.notSQLHelp"))}
      />
    );
  }
  if (engines.isPending) {
    return <Skeleton className="h-32 w-full" />;
  }
  if (engines.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("databases.overview.enginesFailed"))}
        error={engines.error}
        onRetry={() => void engines.refetch()}
      />
    );
  }
  const targets = switchTargets(engines.data, engine, version);
  if (targets.length === 0) {
    return (
      <EmptyState
        icon={ArrowRightLeft}
        title={intl.formatMessage(m("databases.switch.none"))}
        description={intl.formatMessage(m("databases.switch.noneHelp"), {
          engine: engineName(intl, engines.data, engine),
          version,
        })}
      />
    );
  }
  return (
    <Switcher
      id={resource.id}
      name={spec.name}
      engines={engines.data}
      current={{ engine, version }}
      targets={targets}
    />
  );
}

function Switcher({
  id,
  name,
  engines,
  current,
  targets,
}: {
  id: string;
  name: string;
  engines: readonly EngineInfo[];
  current: { engine: string; version: string };
  targets: { engine: Engine; version: string }[];
}) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const kinds = useDatabaseKinds();
  const change = useChange();
  const selectId = useId();
  const acceptId = useId();
  const [choice, setChoice] = useState<string>("");
  const [accept, setAccept] = useState(false);
  const target = targets.find((t) => `${t.engine}:${t.version}` === choice);
  const check = useCompatibility(id, target);
  const problems = check.data?.problems ?? [];
  const blocking = problems.filter((p) => p.blocking);
  const warnings = problems.filter((p) => !p.blocking);
  const title = (t: { engine: string; version: string }) =>
    intl.formatMessage(m("databases.server.engineVersion"), {
      engine: engineName(intl, engines, t.engine),
      version: t.version,
    });
  const ready =
    target && check.isSuccess && blocking.length === 0 && (warnings.length === 0 || accept);
  return (
    <div className="flex max-w-2xl flex-col gap-4">
      <p className="text-sm">
        {intl.formatMessage(m("databases.switch.intro"), { server: name, current: title(current) })}
      </p>
      <div className="flex flex-col gap-1.5">
        <Label htmlFor={selectId}>{intl.formatMessage(m("databases.switch.target"))}</Label>
        <Select
          value={choice}
          onValueChange={(v) => {
            setChoice(v);
            setAccept(false);
          }}
        >
          <SelectTrigger id={selectId} className="w-full sm:w-80">
            <SelectValue placeholder={intl.formatMessage(m("databases.switch.choose"))} />
          </SelectTrigger>
          <SelectContent>
            {targets.map((t) => (
              <SelectItem key={`${t.engine}:${t.version}`} value={`${t.engine}:${t.version}`}>
                {title(t)}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </div>
      {!target ? null : check.isPending ? (
        <Skeleton className="h-16 w-full" />
      ) : check.isError ? (
        <ErrorState
          title={intl.formatMessage(m("databases.switch.checkFailed"))}
          error={check.error}
          onRetry={() => void check.refetch()}
        />
      ) : (
        <div className="flex flex-col gap-3">
          {problems.length === 0 ? (
            <Alert tone="success">
              {intl.formatMessage(m("databases.switch.clear"), { target: title(target) })}
            </Alert>
          ) : null}
          {blocking.length > 0 ? (
            <Alert tone="danger" title={intl.formatMessage(m("databases.switch.blocked"))}>
              <ul className="flex list-disc flex-col gap-1 ps-4">
                {blocking.map((p) => (
                  <li key={p.code} className="flex items-start gap-2">
                    <CircleAlert className="mt-0.5 size-4 shrink-0" aria-hidden="true" />
                    <span>{problemText(intl, p)}</span>
                  </li>
                ))}
              </ul>
            </Alert>
          ) : null}
          {warnings.length > 0 ? (
            <Alert tone="warning" title={intl.formatMessage(m("databases.switch.warnings"))}>
              <ul className="flex flex-col gap-1">
                {warnings.map((p) => (
                  <li key={p.code} className="flex items-start gap-2">
                    <TriangleAlert className="mt-0.5 size-4 shrink-0" aria-hidden="true" />
                    <span>{problemText(intl, p)}</span>
                  </li>
                ))}
              </ul>
            </Alert>
          ) : null}
          {warnings.length > 0 && blocking.length === 0 ? (
            <div className="flex items-center gap-2">
              <Checkbox
                id={acceptId}
                checked={accept}
                onCheckedChange={(checked) => setAccept(checked === true)}
              />
              <Label htmlFor={acceptId}>{intl.formatMessage(m("databases.switch.accept"))}</Label>
            </div>
          ) : null}
        </div>
      )}
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(m("databases.switch.how"))}
      </p>
      {allowed("databases.server.switch_engine") ? (
        <Button
          className="self-start"
          disabled={!ready}
          onClick={() => {
            const kind = kinds.server;
            if (!kind || !target) {
              return;
            }
            const input = {
              engine: target.engine,
              version: target.version,
              acceptWarnings: accept,
            };
            change.start(
              intl.formatMessage(m("databases.switch.title"), { target: title(target) }),
              intl.formatMessage(m("databases.switch.how")),
              { send: (options) => runAction(api, kind, id, "switch_engine", input, options) },
            );
          }}
        >
          <ArrowRightLeft aria-hidden="true" />
          {target
            ? intl.formatMessage(m("databases.switch.title"), { target: title(target) })
            : intl.formatMessage(m("databases.switch.button"))}
        </Button>
      ) : null}
      {change.dialog}
    </div>
  );
}

/** A problem the check found, in the person's language when the catalog has its code. */
function problemText(
  intl: ReturnType<typeof useIntl>,
  p: { code: string; message: string; count?: number },
): string {
  const id = `databases.switch.problem.${p.code}`;
  return Object.hasOwn(intl.messages, id)
    ? intl.formatMessage({ id }, { count: p.count ?? 0 })
    : p.message;
}

export default function SwitchEngineTab(props: ResourceContext) {
  return (
    <DatabasesMessages>
      <SwitchEngine {...props} />
    </DatabasesMessages>
  );
}
