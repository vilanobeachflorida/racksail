import { useQuery } from "@tanstack/react-query";
import { Link, useSearch } from "@tanstack/react-router";
import { Lock, ShieldCheck, SquareTerminal } from "lucide-react";
import { useRef, useState } from "react";
import { useIntl } from "react-intl";
import { useStepUp } from "@/app/identity/step-up";
import { usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { Terminal } from "@/design/components/terminal";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { AccountSelect } from "../account-select";
import { filesKey, openRoot, openShell, paths, type TerminalTicket } from "../api";
import { FilesPage, FilesScreen, ListSkeleton, m, useAccountChoice } from "../parts";
import { ticketTransport } from "../transport";

/** Whether an account has shell access, which its terminal needs. */
export function useShellOf(account: string) {
  const api = useApi();
  return useQuery({
    queryKey: [...filesKey, "shell", account],
    queryFn: async () =>
      (
        await unwrap(
          api.GET("/api/v1/files/shells", {
            params: { query: { scope: `account:${account}`, limit: 1 } },
          }),
        )
      ).items?.[0] ?? null,
    enabled: account !== "",
  });
}

/** An account's shell in the browser, once someone asks for it. */
export function AccountTerminal({
  account,
  slug,
  dir,
}: {
  account: string;
  slug: string;
  dir: string;
}) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const shell = useShellOf(account);
  const [open, setOpen] = useState(false);
  if (!allowed("files.shell.terminal")) {
    return (
      <EmptyState
        icon={Lock}
        title={intl.formatMessage(m("files.terminal.denied"))}
        description={intl.formatMessage(m("files.terminal.deniedHelp"))}
      />
    );
  }
  if (shell.isPending) {
    return <ListSkeleton rows={3} />;
  }
  if (shell.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("files.terminal.loadFailed"))}
        error={shell.error}
        onRetry={() => void shell.refetch()}
      />
    );
  }
  if (!shell.data) {
    return (
      <EmptyState
        icon={SquareTerminal}
        title={intl.formatMessage(m("files.terminal.noShell"), { slug })}
        description={intl.formatMessage(m("files.terminal.noShellHelp"))}
        action={
          allowed("files.shell.create") ? (
            <Button asChild>
              <Link to={paths.keys} search={{ account }}>
                {intl.formatMessage(m("files.terminal.turnOn"))}
              </Link>
            </Button>
          ) : undefined
        }
      />
    );
  }
  if (!open) {
    return (
      <EmptyState
        icon={SquareTerminal}
        title={intl.formatMessage(m("files.terminal.ready"), { slug })}
        description={intl.formatMessage(
          dir ? m("files.terminal.readyIn") : m("files.terminal.readyHelp"),
          { dir },
        )}
        action={
          <Button onClick={() => setOpen(true)}>
            <SquareTerminal aria-hidden="true" />
            {intl.formatMessage(m("files.terminal.open"))}
          </Button>
        }
      />
    );
  }
  return (
    <div className="flex flex-col gap-2">
      <Terminal
        key={`${account}/${dir}`}
        label={intl.formatMessage(m("files.terminal.label"), { slug })}
        connect={() =>
          ticketTransport(
            () => openShell(api, account, dir, 80, 24),
            (error) => errorMessage(intl, error),
          )
        }
        className="h-[70vh] w-full"
      />
      <p className="text-muted-foreground text-xs">
        {intl.formatMessage(m("files.terminal.logged"))}
      </p>
    </div>
  );
}

/** The server's sign-in prompt, behind confirming it's you. */
function RootTerminal() {
  const intl = useIntl();
  const api = useApi();
  const { guard } = useStepUp();
  const [open, setOpen] = useState(false);
  const [problem, setProblem] = useState("");
  // The ticket confirming it's you got, which the terminal's first
  // connection uses; connecting again asks for another.
  const first = useRef<TerminalTicket | null>(null);
  const ask = () => {
    const ticket = first.current;
    first.current = null;
    return ticket ? Promise.resolve(ticket) : guard(() => openRoot(api, 80, 24));
  };
  if (!open) {
    return (
      <div className="flex flex-col gap-4">
        {problem ? <Alert tone="danger">{problem}</Alert> : null}
        <EmptyState
          icon={ShieldCheck}
          title={intl.formatMessage(m("files.terminal.rootTitle"))}
          description={intl.formatMessage(m("files.terminal.rootHelp"))}
          action={
            <Button
              onClick={async () => {
                setProblem("");
                try {
                  // Confirming it's you happens here, before the terminal shows.
                  first.current = await guard(() => openRoot(api, 80, 24));
                  setOpen(true);
                } catch (error) {
                  setProblem(errorMessage(intl, error));
                }
              }}
            >
              <SquareTerminal aria-hidden="true" />
              {intl.formatMessage(m("files.terminal.openRoot"))}
            </Button>
          }
        />
      </div>
    );
  }
  return (
    <div className="flex flex-col gap-2">
      <Terminal
        label={intl.formatMessage(m("files.terminal.rootLabel"))}
        connect={() => ticketTransport(ask, (error) => errorMessage(intl, error))}
        className="h-[70vh] w-full"
      />
      <p className="text-muted-foreground text-xs">
        {intl.formatMessage(m("files.terminal.rootLogged"))}
      </p>
    </div>
  );
}

/** /files/terminal: a shell of an account, or the server's sign-in prompt for admins. */
function TerminalScreen() {
  const intl = useIntl();
  const allowed = usePermission();
  const search = useSearch({ strict: false }) as { dir?: unknown; root?: unknown };
  const choice = useAccountChoice();
  const canRoot = allowed("files.terminal.root");
  const [mode, setMode] = useState<"account" | "root">(
    search.root === true || search.root === "true" ? "root" : "account",
  );
  const dir = typeof search.dir === "string" ? search.dir : "";
  usePageTitle(intl.formatMessage(m("files.terminal.title")));
  const terminal =
    mode === "root" && canRoot ? (
      <RootTerminal />
    ) : choice.isPending ? (
      <ListSkeleton rows={3} />
    ) : choice.isError ? (
      <ErrorState
        title={intl.formatMessage(m("files.account.loadFailed"))}
        error={choice.error}
        onRetry={choice.refetch}
      />
    ) : !choice.account ? (
      <EmptyState
        icon={SquareTerminal}
        title={intl.formatMessage(m("files.account.none"))}
        description={intl.formatMessage(m("files.account.noneHelp"))}
      />
    ) : (
      <AccountTerminal
        key={choice.account.id}
        account={choice.account.id}
        slug={choice.account.spec.slug}
        dir={dir}
      />
    );
  return (
    <FilesPage
      wide
      title={intl.formatMessage(m("files.terminal.title"))}
      description={intl.formatMessage(m("files.terminal.description"))}
      actions={
        mode === "account" && choice.account ? (
          <AccountSelect
            accounts={choice.accounts}
            value={choice.account.id}
            onChange={choice.choose}
          />
        ) : undefined
      }
    >
      {canRoot ? (
        <Tabs value={mode} onValueChange={(v) => setMode(v === "root" ? "root" : "account")}>
          <TabsList>
            <TabsTrigger value="account">
              {intl.formatMessage(m("files.terminal.accountTab"))}
            </TabsTrigger>
            <TabsTrigger value="root">
              {intl.formatMessage(m("files.terminal.rootTab"))}
            </TabsTrigger>
          </TabsList>
          {/* The tabs choose whose shell the terminal is. */}
          <TabsContent value={mode}>{terminal}</TabsContent>
        </Tabs>
      ) : (
        terminal
      )}
    </FilesPage>
  );
}

export default function TerminalPage() {
  return (
    <FilesScreen>
      <TerminalScreen />
    </FilesScreen>
  );
}
