import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  Cpu,
  Gauge,
  KeyRound,
  Plug,
  Settings,
  SquareTerminal,
  Stethoscope,
  Trash2,
  Users,
} from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { formatRelative } from "@/app/identity/util";
import { usePermission } from "@/app/modules";
import { useShell } from "@/app/shell-state";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { ConfirmDialog } from "@/design/components/ui/confirm-dialog";
import { Alert, Badge } from "@/design/components/ui/display";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import {
  type Conversation,
  conversationsKey,
  deleteConversation,
  deleteConversations,
  useConversations,
  useStatus,
} from "./api";
import { m } from "./ids";
import { AiScreen, formatTokens, Gate, NoModel, ScreenHeader, Section } from "./parts";

const links = [
  {
    to: "/ai/providers",
    icon: Plug,
    title: m("ai.overview.providers"),
    description: m("ai.overview.providers.description"),
    permission: "ai.provider.read",
  },
  {
    to: "/ai/models",
    icon: Cpu,
    title: m("ai.overview.models"),
    description: m("ai.overview.models.description"),
    permission: "ai.model.read",
  },
  {
    to: "/ai/terminal",
    icon: SquareTerminal,
    title: m("ai.overview.terminal"),
    description: m("ai.overview.terminal.description"),
    permission: "ai.terminal.open",
  },
  {
    to: "/ai/access",
    icon: Users,
    title: m("ai.overview.access"),
    description: m("ai.overview.access.description"),
    permission: "ai.access.read",
  },
  {
    to: "/ai/usage",
    icon: Gauge,
    title: m("ai.overview.usage"),
    description: m("ai.overview.usage.description"),
    permission: "ai.usage.read",
  },
  {
    to: "/ai/diagnostics",
    icon: Stethoscope,
    title: m("ai.overview.diagnostics"),
    description: m("ai.overview.diagnostics.description"),
    permission: "ai.chat.use",
  },
  {
    to: "/settings/ai/ai",
    icon: Settings,
    title: m("ai.overview.settings"),
    description: m("ai.overview.settings.description"),
    permission: "core.module.update",
  },
] as const;

function Conversations() {
  const intl = useIntl();
  const api = useApi();
  const queryClient = useQueryClient();
  const list = useConversations();
  const [confirm, setConfirm] = useState(false);
  const [failure, setFailure] = useState<unknown>(null);
  const rows = list.data ?? [];
  const remove = async (row: Conversation) => {
    try {
      await deleteConversation(api, row.id);
      void queryClient.invalidateQueries({ queryKey: conversationsKey });
    } catch (err) {
      setFailure(err);
    }
  };
  return (
    <Section
      title={intl.formatMessage(m("ai.history"))}
      description={intl.formatMessage(m("ai.overview.history.description"))}
      actions={
        rows.length > 0 ? (
          <Button aria-haspopup="dialog" variant="outline" onClick={() => setConfirm(true)}>
            {intl.formatMessage(m("ai.history.deleteAll"))}
          </Button>
        ) : null
      }
    >
      {failure ? <Alert tone="danger">{errorMessage(intl, failure)}</Alert> : null}
      {list.isError ? <Alert tone="danger">{errorMessage(intl, list.error)}</Alert> : null}
      {list.isSuccess && rows.length === 0 ? (
        <p className="text-muted-foreground text-sm">{intl.formatMessage(m("ai.history.empty"))}</p>
      ) : null}
      <ul className="flex flex-col divide-y divide-border rounded-md border border-border">
        {rows.map((row) => (
          <li key={row.id} className="flex items-center gap-3 px-3 py-2">
            <div className="flex min-w-0 flex-1 flex-col">
              <span className="truncate">{row.title}</span>
              <span className="text-muted-foreground text-xs">
                {intl.formatMessage(m("ai.overview.history.row"), {
                  when: formatRelative(intl, row.updated),
                  mode: row.mode,
                })}
              </span>
            </div>
            <Button
              size="icon-sm"
              variant="ghost"
              aria-label={intl.formatMessage(m("ai.history.delete"), { title: row.title })}
              onClick={() => void remove(row)}
            >
              <Trash2 aria-hidden="true" />
            </Button>
          </li>
        ))}
      </ul>
      <ConfirmDialog
        open={confirm}
        onOpenChange={setConfirm}
        title={intl.formatMessage(m("ai.history.deleteAll.title"))}
        description={intl.formatMessage(m("ai.history.deleteAll.description"), {
          count: rows.length,
        })}
        confirmLabel={intl.formatMessage(m("ai.history.deleteAll"))}
        destructive
        onConfirm={async () => {
          try {
            await deleteConversations(api);
            void queryClient.invalidateQueries({ queryKey: conversationsKey });
          } catch (err) {
            setFailure(err);
          } finally {
            setConfirm(false);
          }
        }}
      />
    </Section>
  );
}

function Overview() {
  const intl = useIntl();
  const status = useStatus();
  const allowed = usePermission();
  const shell = useShell();
  const data = status.data;
  const origin = typeof window === "undefined" ? "" : window.location.origin;
  return (
    <Gate
      pending={status.isPending}
      error={status.error}
      failed={intl.formatMessage(m("ai.overview.failed"))}
      onRetry={() => void status.refetch()}
    >
      <div className="mx-auto flex max-w-5xl flex-col gap-8">
        <ScreenHeader
          title={intl.formatMessage(m("ai.overview.title"))}
          description={intl.formatMessage(m("ai.overview.description"))}
          actions={
            <Button onClick={() => shell.setAssistantOpen(true)}>
              {intl.formatMessage(m("ai.overview.open"))}
            </Button>
          }
        />
        {data && !data.configured ? <NoModel /> : null}
        {data ? (
          <div className="grid gap-4 md:grid-cols-3">
            <Card>
              <CardHeader>
                <CardTitle>{intl.formatMessage(m("ai.overview.modelsTitle"))}</CardTitle>
                <CardDescription>
                  {data.localOnly
                    ? intl.formatMessage(m("ai.overview.localOnly"))
                    : intl.formatMessage(m("ai.overview.modelsCount"), {
                        count: data.models?.length ?? 0,
                      })}
                </CardDescription>
              </CardHeader>
              <CardContent className="flex flex-wrap gap-1">
                {(data.models ?? []).map((c) => (
                  <Badge key={c.ref} variant={c.default ? "accent" : "neutral"}>
                    {/* A local model goes by its title, as the dock names it. */}
                    {c.local && c.title ? (
                      intl.formatMessage(m("ai.model.local"), { name: c.title })
                    ) : (
                      <span className="font-mono">{c.ref}</span>
                    )}
                  </Badge>
                ))}
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{intl.formatMessage(m("ai.overview.month"))}</CardTitle>
                <CardDescription>
                  {data.budget !== undefined
                    ? intl.formatMessage(m("ai.usage.budget"), {
                        used: formatTokens(intl, data.usedTokens),
                        budget: formatTokens(intl, data.budget),
                      })
                    : intl.formatMessage(m("ai.usage.used"), {
                        used: formatTokens(intl, data.usedTokens),
                      })}
                </CardDescription>
              </CardHeader>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{intl.formatMessage(m("ai.mode.label"))}</CardTitle>
                <CardDescription>
                  {intl.formatMessage(m("ai.mode.withDescription"), {
                    mode: intl.formatMessage(m("ai.mode"), { mode: data.mode }),
                    description: intl.formatMessage(m("ai.mode.description"), { mode: data.mode }),
                  })}
                </CardDescription>
              </CardHeader>
            </Card>
          </div>
        ) : null}
        <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
          {links
            .filter((l) => allowed(l.permission))
            .map((l) => (
              <Link
                key={l.to}
                to={l.to}
                className="flex gap-3 rounded-lg border border-border bg-card p-4 hover:bg-accent focus-visible:focus-ring"
              >
                <l.icon className="mt-0.5 size-5 text-muted-foreground" aria-hidden="true" />
                <span className="flex flex-col gap-0.5">
                  <span className="font-medium">{intl.formatMessage(l.title)}</span>
                  <span className="text-muted-foreground text-sm">
                    {intl.formatMessage(l.description)}
                  </span>
                </span>
              </Link>
            ))}
        </div>
        {allowed("ai.mcp.use") ? (
          <Section
            title={intl.formatMessage(m("ai.mcp.title"))}
            description={intl.formatMessage(m("ai.mcp.description"))}
          >
            <div className="flex flex-col gap-2 rounded-md border border-border p-3 text-sm">
              <span className="flex items-center gap-2">
                <KeyRound className="size-4 text-muted-foreground" aria-hidden="true" />
                {intl.formatMessage(m("ai.mcp.token"))}
              </span>
              <code
                translate="no"
                className="break-all rounded bg-muted px-2 py-1 font-mono text-xs"
              >
                {`${origin}/api/v1/ai/mcp`}
              </code>
            </div>
          </Section>
        ) : null}
        <Conversations />
      </div>
    </Gate>
  );
}

export default function AiOverview() {
  return (
    <AiScreen>
      <Overview />
    </AiScreen>
  );
}
