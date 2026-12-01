import { Copy } from "lucide-react";
import { type ReactNode, useCallback, useState } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { copyText } from "@/app/identity/util";
import { usePermission } from "@/app/modules";
import { ScreenMessages } from "@/app/screens/catalog";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { type ChangeRequest, useChangeFlow } from "@/app/screens/changes/flow";
import { useKindLabels } from "@/app/screens/resources/labels";
import { When } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Alert, Badge, Progress } from "@/design/components/ui/display";
import { useFormat } from "@/lib/format";
import {
  type HubProblem,
  type JoinTicket,
  type MoveStatus,
  type PanelOnly,
  type Refusal,
  type Role,
  type ServerStatus,
  type StandbyStatus,
  share,
  useRanking,
} from "./api";
import { ClusterMessages } from "./i18n";
import { m } from "./m";

/**
 * Shows a screen once its words have loaded: the module's screens' and
 * the panel's, which the parts it shares with the panel's screens use,
 * such as a resource's phase.
 */
export function ClusterScreen({ children }: { children: () => ReactNode }) {
  return (
    <ScreenMessages>
      <ClusterMessages>{children()}</ClusterMessages>
    </ScreenMessages>
  );
}

/** Whether a server answers, has yet to join, or doesn't answer. */
export function OnlineBadge({ status }: { status: ServerStatus | undefined }) {
  const intl = useIntl();
  if (!status?.joinedAt) {
    return <Badge variant="neutral">{intl.formatMessage(m("cluster.server.waiting"))}</Badge>;
  }
  return status.online ? (
    <Badge variant="success">{intl.formatMessage(m("cluster.server.online"))}</Badge>
  ) : (
    <Badge variant="danger">{intl.formatMessage(m("cluster.server.offline"))}</Badge>
  );
}

/** How a server's release stands to the panel's. */
export function SkewBadge({ skew }: { skew: ServerStatus["skew"] }) {
  const intl = useIntl();
  switch (skew) {
    case "same":
      return <Badge variant="success">{intl.formatMessage(m("cluster.skew.same"))}</Badge>;
    case "behind":
      return <Badge variant="warning">{intl.formatMessage(m("cluster.skew.behind"))}</Badge>;
    case "ahead":
      return <Badge variant="danger">{intl.formatMessage(m("cluster.skew.ahead"))}</Badge>;
    case "unsupported":
      return <Badge variant="danger">{intl.formatMessage(m("cluster.skew.unsupported"))}</Badge>;
    default:
      return <span className="text-muted-foreground">-</span>;
  }
}

/** Why a server can't take a new resource, in the reader's language. */
export function refusalText(intl: IntlShape, refusal: Refusal | undefined): string {
  if (!refusal) {
    return "";
  }
  return intl.formatMessage(m(`cluster.refusal.${refusal.code}`), {
    role: refusal.role ? intl.formatMessage(m(`cluster.role.${refusal.role as Role}`)) : "",
    label: refusal.label ?? "",
    count: refusal.count ?? 0,
    percent: refusal.percent ?? 0,
  });
}

/**
 * What an account, or a resource needing role, goes without on another
 * server than the panel's own, as the placement ranking says: what the
 * modules that are on run on the panel's server alone. Only who may see
 * the ranking reads it; for anyone else it is empty.
 */
export function usePanelOnly(role: Role = "web"): readonly PanelOnly[] {
  const allowed = usePermission();
  const ranking = useRanking(role, allowed("cluster.server.read"));
  return ranking.data?.panelOnly ?? [];
}

/**
 * A note of what runs on the panel's own server alone, which something on
 * another server goes without; nothing when it goes without nothing.
 */
export function PanelOnlyNote({ title, items }: { title: string; items: readonly PanelOnly[] }) {
  const intl = useIntl();
  if (items.length === 0) {
    return null;
  }
  return (
    <Alert tone="info" title={title}>
      <ul className="flex list-disc flex-col gap-1 ps-5 text-sm">
        {items.map((item) => (
          <li key={item}>{intl.formatMessage(m(`cluster.panelOnly.${item}`))}</li>
        ))}
      </ul>
    </Alert>
  );
}

/** What a problem the panel reports says, translated when the catalogs know its code. */
export function problemText(intl: IntlShape, problem: HubProblem): string {
  const id = `error.${problem.code}`;
  if (!Object.hasOwn(intl.messages, id)) {
    return problem.message;
  }
  const values: Record<string, string | number | boolean> = {};
  for (const [key, value] of Object.entries(problem.params ?? {})) {
    values[key] =
      typeof value === "string" || typeof value === "number" || typeof value === "boolean"
        ? value
        : JSON.stringify(value);
  }
  return intl.formatMessage({ id }, values);
}

/** How far a move got. */
export function StageBadge({ stage }: { stage: MoveStatus["stage"] }) {
  const intl = useIntl();
  if (!stage) {
    return <Badge variant="neutral">{intl.formatMessage(m("cluster.stage.waiting"))}</Badge>;
  }
  const variant = (
    {
      copying: "info",
      ready: "neutral",
      "cutting-over": "info",
      "cut-over": "success",
      finished: "success",
      failed: "danger",
    } as const
  )[stage];
  return <Badge variant={variant}>{intl.formatMessage(m(`cluster.stage.${stage}`))}</Badge>;
}

/** How a standby pair stands. */
export function StateBadge({ state }: { state: StandbyStatus["state"] }) {
  const intl = useIntl();
  if (!state) {
    return <Badge variant="neutral">{intl.formatMessage(m("cluster.stage.waiting"))}</Badge>;
  }
  const variant = (
    {
      "standing-by": "success",
      "failing-over": "warning",
      "failed-over": "warning",
      "failing-back": "info",
    } as const
  )[state];
  return <Badge variant={variant}>{intl.formatMessage(m(`cluster.state.${state}`))}</Badge>;
}

/** How much of something is used, as a bar with the free part in words. */
export function Meter({
  label,
  free,
  total,
  binary,
}: {
  label: string;
  free: number | undefined;
  total: number | undefined;
  binary?: boolean;
}) {
  const intl = useIntl();
  const format = useFormat();
  const s = share(free, total);
  if (s === undefined || total === undefined || free === undefined) {
    return (
      <div className="flex flex-col gap-1">
        <span className="text-muted-foreground text-xs">{label}</span>
        <span className="text-muted-foreground text-sm">
          {intl.formatMessage(m("cluster.capacity.unknown"))}
        </span>
      </div>
    );
  }
  const used = 1 - s;
  return (
    <div className="flex flex-col gap-1">
      <span className="text-muted-foreground text-xs">{label}</span>
      <Progress
        value={used * 100}
        tone={used > 0.9 ? "danger" : used > 0.75 ? "warning" : "accent"}
        aria-label={label}
      />
      <span className="text-xs tabular-nums">
        {intl.formatMessage(m("cluster.capacity.free"), {
          free: format.bytes(free, { binary }),
          total: format.bytes(total, { binary }),
        })}
      </span>
    </div>
  );
}

/** A join token with the command that joins the server, shown this once. */
export function TicketView({ ticket }: { ticket: JoinTicket }) {
  const intl = useIntl();
  const [copied, setCopied] = useState(false);
  if (!ticket.token || !ticket.command) {
    return null;
  }
  const command = ticket.command;
  return (
    <Alert tone="warning" title={intl.formatMessage(m("cluster.ticket.title"))}>
      <div className="flex flex-col gap-3">
        <p className="text-sm">{intl.formatMessage(m("cluster.ticket.intro"))}</p>
        <pre className="overflow-x-auto whitespace-pre-wrap break-all rounded-md bg-muted p-3 font-mono text-xs">
          {command}
        </pre>
        <div className="flex flex-wrap items-center gap-3">
          <Button
            variant="outline"
            size="sm"
            onClick={() => void copyText(command).then((ok) => setCopied(ok))}
          >
            <Copy aria-hidden="true" />
            {intl.formatMessage(copied ? m("cluster.ticket.copied") : m("cluster.ticket.copy"))}
          </Button>
          {ticket.expires ? (
            <span className="text-muted-foreground text-xs">
              {intl.formatMessage(m("cluster.ticket.expires"))} <When time={ticket.expires} />
            </span>
          ) : null}
        </div>
        <p className="text-muted-foreground text-xs">
          {intl.formatMessage(m("cluster.ticket.fingerprint"), {
            fingerprint: ticket.fingerprint ?? "",
          })}
        </p>
      </div>
    </Alert>
  );
}

/**
 * Takes a change the module's own endpoints make, such as adding a server,
 * through its preview and applying it in the panel's change dialog.
 */
export function useChange(): {
  start: (title: string, description: string | undefined, request: ChangeRequest) => void;
  dialog: ReactNode;
} {
  const labels = useKindLabels();
  const flow = useChangeFlow();
  const [open, setOpen] = useState(false);
  const [what, setWhat] = useState<{ title: string; description?: string } | null>(null);
  const start = useCallback(
    (title: string, description: string | undefined, request: ChangeRequest) => {
      setWhat(description ? { title, description } : { title });
      setOpen(true);
      // What kept the change from planning shows in the dialog.
      flow.preview(request).catch(() => {});
    },
    [flow],
  );
  const dialog = what ? (
    <ChangeDialog
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (!next) {
          setWhat(null);
        }
      }}
      title={what.title}
      {...(what.description ? { description: what.description } : {})}
      flow={flow}
      kindLabel={labels.kind}
      resourceName={labels.resourceName}
    />
  ) : null;
  return { start, dialog };
}
