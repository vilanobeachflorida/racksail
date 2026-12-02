import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { type LucideIcon, Plus } from "lucide-react";
import { type ReactNode, useCallback, useId, useState } from "react";
import { useIntl } from "react-intl";
import { isOn, useModuleStates, usePermission } from "@/app/modules";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { type ChangeRequest, useChangeFlow } from "@/app/screens/changes/flow";
import { useKindLabels } from "@/app/screens/resources/labels";
import { ModuleOff } from "@/app/screens/resources/layout";
import { Button } from "@/design/components/ui/button";
import { Label } from "@/design/components/ui/field";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState } from "@/design/components/ui/states";
import { toast } from "@/design/components/ui/toaster";
import type { ChangeSet } from "@/lib/changes";
import { errorMessage } from "@/lib/errors";
import { type Account, useAccounts } from "./api";
import { FilesMessages } from "./i18n";
import { m } from "./m";

export { m };

/** A screen of the module: its heading, what it is for, its one action and what it shows. */
export function FilesPage({
  title,
  description,
  actions,
  children,
  wide,
}: {
  title: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
  /** Screens that show a lot, such as the file manager, take the whole width. */
  wide?: boolean;
}) {
  return (
    <div className={wide ? "flex flex-col gap-6" : "mx-auto flex max-w-6xl flex-col gap-6"}>
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex min-w-0 max-w-3xl flex-col gap-1">
          <h1 className="break-words font-semibold text-2xl">{title}</h1>
          {description ? <p className="text-muted-foreground">{description}</p> : null}
        </div>
        {actions ? <div className="flex flex-wrap gap-2">{actions}</div> : null}
      </div>
      {children}
    </div>
  );
}

/** A part of a screen, as a card with a heading. */
export function Section({
  title,
  description,
  actions,
  children,
}: {
  title: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  children?: ReactNode;
}) {
  return (
    <section className="flex flex-col gap-4 rounded-lg border border-border bg-card p-5">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex min-w-0 flex-col gap-1">
          <h2 className="font-semibold text-lg">{title}</h2>
          {description ? <p className="text-muted-foreground text-sm">{description}</p> : null}
        </div>
        {actions ? <div className="flex flex-wrap gap-2">{actions}</div> : null}
      </div>
      {children}
    </section>
  );
}

/** Skeleton rows while a list loads. */
export function ListSkeleton({ rows = 6 }: { rows?: number }) {
  return (
    <div className="flex flex-col gap-2">
      {Array.from({ length: rows }, (_, i) => (
        // biome-ignore lint/suspicious/noArrayIndexKey: skeleton rows are nothing but their place
        <Skeleton key={i} className="h-9 w-full" />
      ))}
    </div>
  );
}

/** The account a screen works on: the one its address names, or the first one. */
export function useAccountChoice(): {
  accounts: readonly Account[];
  account: Account | undefined;
  choose: (id: string) => void;
  isPending: boolean;
  isError: boolean;
  error: unknown;
  refetch: () => void;
} {
  const accounts = useAccounts();
  const search = useSearch({ strict: false }) as { account?: unknown };
  const navigate = useNavigate();
  const list = accounts.data ?? [];
  const asked = typeof search.account === "string" ? search.account : "";
  const account = list.find((a) => a.id === asked) ?? list[0];
  const choose = useCallback(
    (id: string) =>
      void navigate({
        to: ".",
        search: (prev: Record<string, unknown>) => ({ ...prev, account: id, path: undefined }),
      }),
    [navigate],
  );
  return {
    accounts: list,
    account,
    choose,
    isPending: accounts.isPending,
    isError: accounts.isError,
    error: accounts.error,
    refetch: () => void accounts.refetch(),
  };
}

/**
 * What a screen shows before there's an account, whose files, SFTP users
 * and terminals it would show: the first step is opening one, with its
 * hosting on the customers' screen while hosting is on, or on the
 * accounts' screen otherwise.
 */
export function NoAccounts({ icon }: { icon?: LucideIcon }) {
  const intl = useIntl();
  const allowed = usePermission();
  const hosting = isOn(useModuleStates(), "hosting");
  return (
    <EmptyState
      icon={icon}
      title={intl.formatMessage(m("files.account.none"))}
      description={intl.formatMessage(m("files.account.noneHelp"))}
      action={
        allowed("core.account.create") ? (
          <Button asChild>
            <Link to={hosting ? "/hosting/open" : "/accounts?new=1"}>
              <Plus aria-hidden="true" />
              {intl.formatMessage(m("files.account.open"))}
            </Link>
          </Button>
        ) : undefined
      }
    />
  );
}

/** Chooses the account a screen works on, when there is more than one. */
export function AccountSelect({
  accounts,
  value,
  onChange,
}: {
  accounts: readonly Account[];
  value: string;
  onChange: (id: string) => void;
}) {
  const intl = useIntl();
  const id = useId();
  if (accounts.length < 2) {
    return null;
  }
  return (
    <div className="flex items-center gap-2">
      <Label htmlFor={id}>{intl.formatMessage(m("files.account.label"))}</Label>
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger id={id} className="w-64">
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {accounts.map((a) => (
            <SelectItem key={a.id} value={a.id}>
              {intl.formatMessage(m("files.account.option"), {
                name: a.spec.name,
                slug: a.spec.slug,
              })}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  );
}

/** A screen of the module, with its words, saying so while the module is off. */
export function FilesScreen({ children }: { children: ReactNode }) {
  return (
    <FilesMessages>
      <WhenOn>{children}</WhenOn>
    </FilesMessages>
  );
}

function WhenOn({ children }: { children: ReactNode }) {
  const states = useModuleStates();
  if (!isOn(states, "files")) {
    return <ModuleOff module="files" />;
  }
  return children;
}

/** Says what went wrong with a file operation in a toast. */
export function useFailure(): (error: unknown) => void {
  const intl = useIntl();
  return useCallback((error: unknown) => toast.error(errorMessage(intl, error)), [intl]);
}

/**
 * Takes a change of the module's settings through its preview and
 * applying it, in the panel's change dialog: start opens the dialog on the
 * preview.
 */
export function useChange(options: { onApplied?: (applied: ChangeSet) => void } = {}): {
  start: (title: string, description: string | undefined, request: ChangeRequest) => void;
  dialog: ReactNode;
} {
  const labels = useKindLabels();
  const flow = useChangeFlow(options.onApplied ? { onApplied: options.onApplied } : {});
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
