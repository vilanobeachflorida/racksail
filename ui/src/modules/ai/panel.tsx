import { useQueryClient } from "@tanstack/react-query";
import { Link, useRouterState } from "@tanstack/react-router";
import { ChevronDown, History, Plus, Sparkles, Trash2, X } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { type OnScreen, useOnScreen } from "@/app/contributions";
import { useSession } from "@/app/identity/session";
import { useStepUp } from "@/app/identity/step-up";
import { formatRelative } from "@/app/identity/util";
import { useModuleLoading, usePermission } from "@/app/modules";
import { kindTitle, resourceTitle, useKinds } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { ConfirmDialog } from "@/design/components/ui/confirm-dialog";
import { Alert, Badge } from "@/design/components/ui/display";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from "@/design/components/ui/menu";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ApiError } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { PanelSession } from "@/lib/api/session";
import { errorMessage, problemMessage } from "@/lib/errors";
import type { AssistantPanelProps } from "../types";
import {
  type ConversationDetail,
  type Conversation as ConversationRow,
  conversationKey,
  conversationsKey,
  createConversation,
  type DocHit,
  decide,
  deleteConversation,
  deleteConversations,
  follow,
  type Job,
  type Message,
  type Mode,
  modes,
  type PageContext,
  runShell,
  type StreamError,
  type StreamEvent,
  searchDocs,
  sendMessage,
  statusKey,
  stopAnswer,
  updateConversation,
  useConversation,
  useConversations,
  useStatus,
} from "./api";
import { MessageCard } from "./cards";
import { AiMessages } from "./catalog";
import { Composer, commands, mentionsOf } from "./composer";
import { DownloadBar } from "./download";
import { m } from "./ids";
import { Markdown } from "./markdown";
import { formatTokens } from "./parts";
import { keepSide, onShowTerminal, type Side, storedSide } from "./show-terminal";
import { TerminalView } from "./terminal-view";

/**
 * The accounts of one of the people of several accounts, whose
 * conversations each reach only the account they are in; none for anyone
 * else.
 */
function severalAccounts(session: PanelSession | null) {
  const accounts = session?.accounts ?? [];
  return session?.user.home?.level === "account" && accounts.length > 1 ? accounts : [];
}

/**
 * The account a new conversation starts in, for one of the people of
 * several accounts: the account of what is on screen, when it is one of
 * theirs, so the assistant can reach it, or else the first of them, as the
 * panel picks when none is named.
 */
export function newConversationAccount(
  session: PanelSession | null,
  shown: OnScreen | null,
): string | undefined {
  const accounts = severalAccounts(session);
  const scope = shown?.resource?.scope;
  if (scope?.level === "account" && accounts.some((a) => a.id === scope.id)) {
    return scope.id;
  }
  return accounts.map((a) => a.id).sort()[0];
}

/** The conversation the dock shows, kept for the visit so it carries on where it was. */
const storageKey = "racksail.ai.conversation";

function storedConversation(): string | null {
  try {
    return sessionStorage.getItem(storageKey);
  } catch {
    return null;
  }
}

function keepConversation(id: string | null) {
  try {
    if (id) {
      sessionStorage.setItem(storageKey, id);
    } else {
      sessionStorage.removeItem(storageKey);
    }
  } catch {
    // The dock starts a new conversation next time.
  }
}

// The question the command bar asked last that the dock has handled, kept
// across the dock closing so reopening it doesn't ask it again.
let handledQuestion: number | undefined;

/** The most of an excerpt a message carries, as the server takes it. */
const maxExcerpt = 10_000;

/** What the stream says of the answer being written. */
interface Live {
  running: boolean;
  draft: string;
  state: StreamEvent["state"] | undefined;
  tool: string | undefined;
  error: StreamError | undefined;
  /** Messages the stream brought that the conversation as loaded doesn't have yet. */
  messages: Message[];
}

const idle: Live = {
  running: false,
  draft: "",
  state: undefined,
  tool: undefined,
  error: undefined,
  messages: [],
};

/** The answer's state once an event of the stream arrived. */
export function applyEvent(live: Live, event: StreamEvent): Live {
  switch (event.type) {
    case "delta":
      return { ...live, draft: live.draft + (event.text ?? ""), state: "thinking" };
    case "message": {
      const message = event.message;
      if (!message) {
        return live;
      }
      return {
        ...live,
        messages: [...live.messages.filter((x) => x.seq !== message.seq), message],
        draft: message.role === "assistant" ? "" : live.draft,
      };
    }
    case "state":
      return { ...live, state: event.state, tool: event.tool, error: event.error };
    default:
      return live;
  }
}

/**
 * The prompts of the slash commands that ask the assistant to look into
 * something: about what the command names, about what's on screen, and
 * about an excerpt of the panel's that goes beside the question.
 */
const prompts = {
  explain: [m("ai.prompt.explain"), m("ai.prompt.explainScreen"), m("ai.prompt.explainPicked")],
  fix: [m("ai.prompt.fix"), m("ai.prompt.fixScreen"), m("ai.prompt.fixPicked")],
  logs: [m("ai.prompt.logs"), m("ai.prompt.logsScreen"), m("ai.prompt.logsPicked")],
  index: [m("ai.prompt.index"), m("ai.prompt.indexScreen"), m("ai.prompt.indexPicked")],
  diagnose: [m("ai.prompt.diagnose"), m("ai.prompt.diagnoseScreen"), m("ai.prompt.diagnosePicked")],
} as const;

type PromptName = keyof typeof prompts;

function isPrompt(name: string): name is PromptName {
  return Object.hasOwn(prompts, name);
}

function isMode(value: string): value is Mode {
  return (modes as readonly string[]).includes(value);
}

function PanelSkeleton() {
  return (
    <div className="flex flex-col gap-3 p-4">
      <Skeleton className="h-6 w-1/2" />
      <Skeleton className="h-24 w-full" />
    </div>
  );
}

/**
 * What a message says: a model's own words, or what the panel wrote in
 * the reader's language, as ai.message.<code>.
 */
function messageText(intl: IntlShape, message: Message): string {
  const id = `ai.message.${message.code ?? ""}`;
  if (!message.code || !Object.hasOwn(intl.messages, id)) {
    return message.text ?? "";
  }
  // Counts come as text; plurals need them as numbers.
  const values = Object.fromEntries(
    Object.entries(message.params ?? {}).map(([k, v]) => [k, /^\d+$/.test(v) ? Number(v) : v]),
  );
  return intl.formatMessage({ id }, values);
}

/** One message of a conversation, with its cards. */
function MessageView({
  message,
  waiting,
  deciding,
  onDecide,
  onExplain,
}: {
  message: Message;
  waiting: ReadonlySet<string>;
  deciding: string | null;
  onDecide: (call: string, approve: boolean, shell: boolean) => void;
  onExplain: (line: string) => void;
}) {
  const intl = useIntl();
  const cards = (message.cards ?? []).map((card) => {
    const call = card.type === "approval" ? (card.id ?? "") : "";
    const shell = typeof (card.data as { command?: unknown } | undefined)?.command === "string";
    return (
      <MessageCard
        key={`${card.type}:${card.id ?? ""}:${card.link ?? ""}:${card.title ?? ""}`}
        card={card}
        actions={{
          waiting: call !== "" && waiting.has(call),
          busy: deciding === call,
          onApprove: () => onDecide(call, true, shell),
          onDeny: () => onDecide(call, false, shell),
          onExplain,
        }}
      />
    );
  });
  if (message.role === "user") {
    // What the person picked to ask about shows apart from their words, as
    // the assistant reads it apart from them.
    const excerpt = message.context?.excerpt;
    return (
      <div className="flex flex-col items-end gap-1">
        <p className="max-w-[85%] whitespace-pre-wrap break-words rounded-lg bg-primary-subtle px-3 py-2 text-sm">
          {message.text}
        </p>
        {excerpt ? (
          <pre className="max-h-40 max-w-[85%] overflow-auto whitespace-pre-wrap break-words rounded-md border border-border px-2 py-1 font-mono text-muted-foreground text-xs">
            {excerpt}
          </pre>
        ) : null}
      </div>
    );
  }
  if (message.role === "tool") {
    const tool = message.tool;
    return (
      <div className="flex flex-col gap-2">
        {tool ? (
          <div className="flex flex-wrap items-center gap-2 text-muted-foreground text-xs">
            <span className="font-mono">{tool.name}</span>
            <Badge
              variant={tool.state === "failed" || tool.state === "denied" ? "danger" : "neutral"}
            >
              {intl.formatMessage(m("ai.tool.state"), { state: tool.state })}
            </Badge>
            {tool.risk !== "read" ? (
              <Badge variant="outline">
                {intl.formatMessage(m("ai.risk"), { risk: tool.risk })}
              </Badge>
            ) : null}
            {tool.error ? <span className="text-danger">{tool.error}</span> : null}
          </div>
        ) : null}
        {cards}
      </div>
    );
  }
  const text = messageText(intl, message);
  return (
    <div className="flex flex-col gap-2">
      {text ? <Markdown text={text} /> : null}
      {(message.toolCalls ?? []).length > 0 ? (
        <p className="text-muted-foreground text-xs">
          {intl.formatMessage(m("ai.usingTools"), {
            tools: intl.formatList((message.toolCalls ?? []).map((c) => c.name)),
          })}
        </p>
      ) : null}
      {cards}
    </div>
  );
}

/** The conversations, with deleting one or all of them. */
function HistoryView({
  current,
  retention,
  onOpen,
  onDeleted,
}: {
  current: string | null;
  retention: number | undefined;
  onOpen: (id: string) => void;
  onDeleted: (all: boolean, id?: string) => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const queryClient = useQueryClient();
  const list = useConversations();
  const [confirm, setConfirm] = useState(false);
  const [failure, setFailure] = useState<unknown>(null);
  const remove = async (row: ConversationRow) => {
    try {
      await deleteConversation(api, row.id);
      queryClient.setQueryData<ConversationRow[]>(conversationsKey, (old) =>
        (old ?? []).filter((c) => c.id !== row.id),
      );
      onDeleted(false, row.id);
    } catch (err) {
      setFailure(err);
    }
  };
  const removeAll = async () => {
    try {
      await deleteConversations(api);
      queryClient.setQueryData<ConversationRow[]>(conversationsKey, []);
      onDeleted(true);
    } catch (err) {
      setFailure(err);
    } finally {
      setConfirm(false);
    }
  };
  const rows = list.data ?? [];
  return (
    <div className="flex flex-col gap-3">
      <div className="flex items-center justify-between gap-2">
        <h3 className="font-semibold">{intl.formatMessage(m("ai.history"))}</h3>
        {rows.length > 0 ? (
          <Button
            aria-haspopup="dialog"
            size="sm"
            variant="outline"
            onClick={() => setConfirm(true)}
          >
            {intl.formatMessage(m("ai.history.deleteAll"))}
          </Button>
        ) : null}
      </div>
      {retention ? (
        <p className="text-muted-foreground text-xs">
          {intl.formatMessage(m("ai.history.retention"), { days: retention })}
        </p>
      ) : null}
      {failure ? <Alert tone="danger">{errorMessage(intl, failure)}</Alert> : null}
      {list.isPending ? <Skeleton className="h-24 w-full" /> : null}
      {list.isError ? <Alert tone="danger">{errorMessage(intl, list.error)}</Alert> : null}
      {list.isSuccess && rows.length === 0 ? (
        <p className="text-muted-foreground text-sm">{intl.formatMessage(m("ai.history.empty"))}</p>
      ) : null}
      <ul className="flex flex-col gap-1">
        {rows.map((row) => (
          <li key={row.id} className="flex items-center gap-1">
            <button
              type="button"
              aria-current={row.id === current ? "true" : undefined}
              className="flex min-w-0 flex-1 flex-col rounded-md px-2 py-1.5 text-start hover:bg-accent focus-visible:focus-ring aria-[current]:bg-accent"
              onClick={() => onOpen(row.id)}
            >
              <span className="truncate text-sm">{row.title}</span>
              <span className="text-muted-foreground text-xs">
                {formatRelative(intl, row.updated)}
              </span>
            </button>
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
        onConfirm={removeAll}
      />
    </div>
  );
}

function Panel({ question, questionId, job, excerpt, onClose, hints }: AssistantPanelProps) {
  const intl = useIntl();
  const api = useApi();
  const queryClient = useQueryClient();
  const { guard } = useStepUp();
  const [conversationId, setConversation] = useState<string | null>(storedConversation);
  const [view, setView] = useState<"chat" | "history">("chat");
  const [side, setSide] = useState<Side | null>(storedSide);
  const [live, setLive] = useState<Live>(idle);
  const [failure, setFailure] = useState<unknown>(null);
  const [outgoing, setOutgoing] = useState<string | null>(null);
  const [deciding, setDeciding] = useState<string | null>(null);
  const [newMode, setNewMode] = useState<Mode | null>(null);
  const [model, setModel] = useState<string | null>(null);
  const [withContext, setWithContext] = useState(true);
  const [docs, setDocs] = useState<{ query: string; hits: DocHit[] } | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [help, setHelp] = useState(false);
  const detail = useConversation(conversationId);
  const following = useRef<AbortController | null>(null);
  const end = useRef<HTMLDivElement>(null);

  const shown = useOnScreen();
  // A conversation reaches only the account it is in: for one of the
  // people of several accounts, the dock says which, and answers with
  // what that account allows.
  const { session } = useSession();
  const accounts = severalAccounts(session);
  const newAccount = newConversationAccount(session, shown);
  const account = conversationId ? detail.data?.account : newAccount;
  const accountName = accounts.find((a) => a.id === account)?.name;
  const status = useStatus(true, accounts.length > 0 ? account : undefined);
  const path = useRouterState({ select: (s) => s.location.pathname });
  const kinds = useKinds();
  const shownKind = shown ? kinds.data?.find((k) => k.name === shown.kind) : undefined;
  const onScreen = shown
    ? shown.resource
      ? intl.formatMessage(m("ai.context.resource"), {
          kind: kindTitle(intl, shownKind ?? { name: shown.kind, title: shown.kind }),
          name: resourceTitle(shownKind, shown.resource),
        })
      : kindTitle(intl, shownKind ?? { name: shown.kind, title: shown.kind })
    : null;
  const about = onScreen
    ? intl.formatMessage(withContext ? m("ai.context.on") : m("ai.context.off"), {
        what: onScreen,
      })
    : "";

  const open = useCallback((id: string | null) => {
    following.current?.abort();
    following.current = null;
    keepConversation(id);
    setConversation(id);
    setLive(idle);
    setFailure(null);
    setDocs(null);
    setNotice(null);
    setHelp(false);
    setModel(null);
    setNewMode(null);
  }, []);

  // A conversation that expired or was deleted elsewhere makes way for a new one.
  useEffect(() => {
    if (detail.error instanceof ApiError && detail.error.status === 404) {
      open(null);
    }
  }, [detail.error, open]);

  useEffect(
    () => () => {
      following.current?.abort();
    },
    [],
  );

  const startFollowing = useCallback(
    (id: string, after: number) => {
      following.current?.abort();
      const ctl = new AbortController();
      following.current = ctl;
      setLive({ ...idle, running: true, state: "thinking" });
      void (async () => {
        let last = after;
        for (let attempt = 0; attempt < 3; attempt++) {
          try {
            last = await follow(
              api,
              id,
              last,
              (event) => setLive((l) => applyEvent(l, event)),
              ctl.signal,
            );
            break;
          } catch {
            if (ctl.signal.aborted) {
              return;
            }
            await new Promise((resolve) => setTimeout(resolve, 500 * (attempt + 1)));
          }
        }
        if (ctl.signal.aborted) {
          return;
        }
        await queryClient.invalidateQueries({ queryKey: conversationKey(id) });
        void queryClient.invalidateQueries({ queryKey: conversationsKey });
        void queryClient.invalidateQueries({ queryKey: statusKey });
        if (following.current === ctl) {
          following.current = null;
          setLive((l) => ({ ...idle, state: l.state, error: l.error }));
        }
      })();
    },
    [api, queryClient],
  );

  // An answer still being written when the dock opens is followed from its start.
  const running = detail.data?.running ?? false;
  useEffect(() => {
    if (running && conversationId && !following.current) {
      startFollowing(conversationId, 0);
    }
  }, [running, conversationId, startFollowing]);

  const messages = useMemo(() => {
    const all = new Map<number, Message>();
    for (const msg of detail.data?.messages ?? []) {
      all.set(msg.seq, msg);
    }
    for (const msg of live.messages) {
      if (!all.has(msg.seq)) {
        all.set(msg.seq, msg);
      }
    }
    return [...all.values()].sort((a, b) => a.seq - b.seq);
  }, [detail.data, live.messages]);
  const waiting = useMemo(() => new Set(detail.data?.waiting ?? []), [detail.data]);

  // The newest message stays in view as the answer grows.
  // biome-ignore lint/correctness/useExhaustiveDependencies: what is shown changing is what scrolls it
  useEffect(() => {
    end.current?.scrollIntoView?.({ block: "end" });
  }, [messages.length, live.draft, outgoing]);

  // A local model still downloading can't answer yet, so it isn't one to
  // pick; the alert above the conversation follows its download instead.
  const preparing = status.data?.preparing;
  const models = (status.data?.models ?? []).filter((c) => !(preparing && c.local));
  const defaultModel = models.find((c) => c.default) ?? models[0];
  // The dock's other side is the person's assistant terminal, once they
  // have one; it starts there while the chat has no model to answer with.
  const own = status.data?.terminal;
  const noModel = status.isSuccess && models.length === 0;
  const first: Side = noModel && !preparing ? "terminal" : "chat";
  const terminal = own !== undefined && (side ?? first) === "terminal";
  const allowed = usePermission();
  const show = (next: Side) => {
    keepSide(next);
    setSide(next);
  };
  useEffect(() => onShowTerminal(() => setSide("terminal")), []);
  // A conversation's last model that the person may no longer use, as when
  // their account became local-only, isn't what answers next: the default is.
  const lastModel = models.some((c) => c.ref === detail.data?.model)
    ? detail.data?.model
    : undefined;
  const currentModel = model ?? lastModel ?? defaultModel?.ref;
  const mode: Mode = detail.data?.mode ?? newMode ?? status.data?.mode ?? "ask";

  const context = (mentions: string[], excerpt?: string): PageContext | undefined => {
    const c: PageContext = {};
    if (excerpt) {
      c.excerpt = excerpt.slice(0, maxExcerpt);
    }
    if (withContext) {
      c.path = path.slice(0, 500);
      if (shown) {
        c.kind = shown.kind;
        if (shown.resource) {
          c.resource = shown.resource.id;
        }
      }
    }
    if (mentions.length > 0) {
      c.mentions = mentions;
    }
    return Object.keys(c).length > 0 ? c : undefined;
  };

  const send = async (text: string, job: Job, mentions: string[], excerpt?: string) => {
    setFailure(null);
    setDocs(null);
    setNotice(null);
    setHelp(false);
    // Without a model only the dock's own commands, such as /docs, answer;
    // the alert above says where to get one.
    if (status.isSuccess && models.length === 0) {
      setNotice(
        preparing && !preparing.failed
          ? intl.formatMessage(m("ai.preparing.wait"), { model: preparing.title })
          : intl.formatMessage(m("ai.noModel")),
      );
      return;
    }
    setOutgoing(text);
    try {
      let id = conversationId;
      if (!id) {
        const created = await createConversation(api, newMode ?? undefined, newAccount);
        id = created.id;
        queryClient.setQueryData<ConversationDetail>(conversationKey(id), created);
        keepConversation(id);
        setConversation(id);
      }
      const ctx = context(mentions, excerpt);
      const sent = await sendMessage(api, id, {
        text,
        job,
        language: intl.locale,
        ...(model ? { model } : {}),
        ...(ctx ? { context: ctx } : {}),
      });
      startFollowing(id, sent.after);
      setLive((l) => ({ ...l, messages: [...l.messages, sent.message] }));
      void queryClient.invalidateQueries({ queryKey: conversationsKey });
    } catch (err) {
      setFailure(err);
    } finally {
      setOutgoing(null);
    }
  };

  const changeMode = async (next: Mode) => {
    if (!conversationId) {
      setNewMode(next);
      return;
    }
    try {
      const d = await updateConversation(api, conversationId, { mode: next });
      queryClient.setQueryData(conversationKey(conversationId), d);
    } catch (err) {
      setFailure(err);
    }
  };

  // An excerpt is what the question is about, copied from the panel, such
  // as log lines: it goes beside the person's words, never into them.
  const handle = (input: string, job: Job, mentions: string[], excerpt?: string) => {
    const text = input.trim();
    const slash = /^\/(\w+)\s*([\s\S]*)$/.exec(text);
    if (!slash) {
      void send(text, job, mentions, excerpt);
      return;
    }
    const name = slash[1] ?? "";
    const rest = (slash[2] ?? "").trim();
    const all = [...new Set([...mentions, ...mentionsOf(rest, [])])];
    if (isPrompt(name)) {
      const [about, onScreenPrompt, picked] = prompts[name];
      void send(
        rest
          ? intl.formatMessage(about, { what: rest })
          : intl.formatMessage(excerpt ? picked : onScreenPrompt),
        "diagnosis",
        all,
        excerpt,
      );
      return;
    }
    switch (name) {
      case "new":
        open(null);
        if (rest) {
          void send(rest, job, all, excerpt);
        }
        return;
      case "docs":
        if (!rest) {
          setNotice(intl.formatMessage(m("ai.docs.ask")));
          return;
        }
        searchDocs(api, rest)
          .then((hits) => setDocs({ query: rest, hits }))
          .catch((err: unknown) => setFailure(err));
        return;
      case "mode":
        if (isMode(rest)) {
          void changeMode(rest);
          setNotice(intl.formatMessage(m("ai.notice.mode"), { mode: rest }));
        } else {
          setNotice(intl.formatMessage(m("ai.notice.modes"), { modes: modes.join(", ") }));
        }
        return;
      case "model": {
        const choice = models.find((c) => c.ref === rest || c.model === rest);
        if (choice) {
          setModel(choice.ref);
          setNotice(intl.formatMessage(m("ai.notice.model"), { model: choice.ref }));
        } else {
          setNotice(
            intl.formatMessage(m("ai.notice.models"), {
              models: models.map((c) => c.ref).join(", ") || "-",
            }),
          );
        }
        return;
      }
      case "help":
        setHelp(true);
        return;
      default:
        void send(text, job, all, excerpt);
    }
  };

  // Questions from the command bar and the rest of the panel are answered
  // first, each once, as the job they ask for, a command unless they say.
  const latest = useRef(handle);
  latest.current = handle;
  useEffect(() => {
    if (question && questionId !== undefined && questionId !== handledQuestion) {
      handledQuestion = questionId;
      setView("chat");
      setSide("chat");
      latest.current(question, job ?? "command", [], excerpt);
    }
  }, [question, questionId, job, excerpt]);

  const decideCall = async (call: string, approve: boolean, shell: boolean) => {
    if (!conversationId) {
      return;
    }
    setDeciding(call);
    setFailure(null);
    try {
      const d =
        shell && approve
          ? await guard(() => runShell(api, conversationId, call))
          : await decide(api, conversationId, call, approve);
      queryClient.setQueryData(conversationKey(conversationId), d);
      if (d.running) {
        startFollowing(conversationId, d.lastEvent);
      }
    } catch (err) {
      setFailure(err);
      // The call may have been decided elsewhere, as in another tab, so
      // what the conversation shows catches up rather than offering it.
      void queryClient.invalidateQueries({ queryKey: conversationKey(conversationId) });
    } finally {
      setDeciding(null);
    }
  };

  const stop = async () => {
    if (!conversationId) {
      return;
    }
    try {
      await stopAnswer(api, conversationId);
    } catch (err) {
      setFailure(err);
    }
  };

  const busy = live.running || outgoing !== null;
  const examples = (hints ?? []).flatMap((h) => h.examples ?? []).slice(0, 4);
  const streamError = live.error
    ? problemMessage(intl, {
        code: live.error.code,
        detail: live.error.message,
        status: 0,
        title: live.error.message,
        ...(live.error.params ? { params: live.error.params } : {}),
      } as Parameters<typeof problemMessage>[1])
    : null;
  // A local model is named by its title, when it has one, rather than its file.
  const modelLabel = (ref: string | undefined) =>
    ref === undefined
      ? intl.formatMessage(m("ai.model.none"))
      : ref === "local" || ref.startsWith("local/")
        ? intl.formatMessage(m("ai.model.local"), {
            name:
              status.data?.models?.find((c) => c.ref === ref)?.title ||
              ref.replace(/^local\/?/, ""),
          })
        : ref;

  return (
    <div className="flex h-full min-h-0 flex-col">
      <header className="flex items-center gap-1 border-border border-b px-3 py-2">
        <Sparkles className="size-4 text-primary" aria-hidden="true" />
        <h2 className={own ? "sr-only" : "me-auto font-semibold text-sm"}>
          {intl.formatMessage(m("ai.panel.title"))}
        </h2>
        {own ? (
          <fieldset className="me-auto flex gap-1">
            <legend className="sr-only">{intl.formatMessage(m("ai.side"))}</legend>
            <Button
              size="sm"
              variant={terminal ? "ghost" : "secondary"}
              aria-pressed={!terminal}
              onClick={() => show("chat")}
            >
              {intl.formatMessage(m("ai.side.chat"))}
            </Button>
            <Button
              size="sm"
              variant={terminal ? "secondary" : "ghost"}
              aria-pressed={terminal}
              onClick={() => show("terminal")}
            >
              <span translate="no">{own.title}</span>
            </Button>
          </fieldset>
        ) : null}
        {terminal ? null : (
          <>
            <Button
              size="icon-sm"
              variant="ghost"
              aria-label={intl.formatMessage(m("ai.new"))}
              onClick={() => {
                open(null);
                setView("chat");
              }}
            >
              <Plus aria-hidden="true" />
            </Button>
            <Button
              size="icon-sm"
              variant="ghost"
              aria-label={intl.formatMessage(m("ai.history"))}
              aria-pressed={view === "history"}
              onClick={() => setView(view === "history" ? "chat" : "history")}
            >
              <History aria-hidden="true" />
            </Button>
          </>
        )}
        <Button
          size="icon-sm"
          variant="ghost"
          aria-label={intl.formatMessage(m("ai.close"))}
          onClick={onClose}
        >
          <X aria-hidden="true" />
        </Button>
      </header>
      {terminal && own ? <TerminalView key={own.id} own={own} /> : null}
      {/* The chat stays while the terminal shows, with what someone was writing. */}
      <div className="flex min-h-0 flex-1 flex-col" hidden={terminal}>
        <div className="flex flex-wrap items-center gap-2 border-border border-b px-3 py-1.5 text-xs">
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button size="sm" variant="ghost" className="h-7 px-2">
                <span className="sr-only">{intl.formatMessage(m("ai.model.label"))}</span>
                <span className="max-w-56 truncate" title={modelLabel(currentModel)}>
                  {modelLabel(currentModel)}
                </span>
                <ChevronDown aria-hidden="true" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start">
              <DropdownMenuLabel>{intl.formatMessage(m("ai.model.label"))}</DropdownMenuLabel>
              <DropdownMenuRadioGroup value={currentModel ?? ""} onValueChange={(v) => setModel(v)}>
                {models.map((c) => (
                  <DropdownMenuRadioItem key={c.ref} value={c.ref}>
                    {modelLabel(c.ref)}
                  </DropdownMenuRadioItem>
                ))}
              </DropdownMenuRadioGroup>
            </DropdownMenuContent>
          </DropdownMenu>
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button size="sm" variant="ghost" className="h-7 px-2">
                <span className="sr-only">{intl.formatMessage(m("ai.mode.label"))}</span>
                {intl.formatMessage(m("ai.mode"), { mode })}
                <ChevronDown aria-hidden="true" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start">
              <DropdownMenuLabel>{intl.formatMessage(m("ai.mode.label"))}</DropdownMenuLabel>
              <DropdownMenuRadioGroup
                value={mode}
                onValueChange={(v) => {
                  if (isMode(v)) {
                    void changeMode(v);
                  }
                }}
              >
                {modes.map((value) => (
                  <DropdownMenuRadioItem key={value} value={value}>
                    <span className="flex flex-col">
                      <span>{intl.formatMessage(m("ai.mode"), { mode: value })}</span>
                      <span className="text-muted-foreground text-xs">
                        {intl.formatMessage(m("ai.mode.description"), { mode: value })}
                      </span>
                    </span>
                  </DropdownMenuRadioItem>
                ))}
              </DropdownMenuRadioGroup>
            </DropdownMenuContent>
          </DropdownMenu>
          {accountName ? (
            <span className="max-w-40 truncate text-muted-foreground">
              {intl.formatMessage(m("ai.account"), { name: accountName })}
            </span>
          ) : null}
          {status.data ? (
            <span className="ms-auto text-muted-foreground">
              {status.data.budget !== undefined
                ? intl.formatMessage(m("ai.usage.budget"), {
                    used: formatTokens(intl, status.data.usedTokens),
                    budget: formatTokens(intl, status.data.budget),
                  })
                : intl.formatMessage(m("ai.usage.used"), {
                    used: formatTokens(intl, status.data.usedTokens),
                  })}
            </span>
          ) : null}
        </div>
        <div className="min-h-0 flex-1 overflow-y-auto px-3 py-3" aria-live="polite">
          {view === "history" ? (
            <HistoryView
              current={conversationId}
              retention={status.data?.retentionDays}
              onOpen={(id) => {
                open(id);
                setView("chat");
              }}
              onDeleted={(all, id) => {
                if (all || id === conversationId) {
                  open(null);
                }
              }}
            />
          ) : (
            <div className="flex flex-col gap-4">
              {noModel && preparing ? (
                <Preparing id={preparing.id} title={preparing.title} failed={preparing.failed} />
              ) : noModel ? (
                <Alert tone="warning" title={intl.formatMessage(m("ai.noModel.title"))}>
                  {intl.formatMessage(m("ai.noModel"))}{" "}
                  <Link to="/ai/providers" className="underline">
                    {intl.formatMessage(m("ai.noModel.providers"))}
                  </Link>{" "}
                  <Link to="/ai/models" className="underline">
                    {intl.formatMessage(m("ai.noModel.models"))}
                  </Link>
                  {!own && allowed("ai.terminal.open") ? (
                    <>
                      {" "}
                      <Link to="/ai/terminal" className="underline">
                        {intl.formatMessage(m("ai.noModel.terminal"))}
                      </Link>
                    </>
                  ) : null}
                </Alert>
              ) : null}
              {status.isError ? (
                <Alert tone="danger">{errorMessage(intl, status.error)}</Alert>
              ) : null}
              {messages.length === 0 && !outgoing ? (
                <div className="flex flex-col gap-3">
                  <p className="text-muted-foreground text-sm">
                    {intl.formatMessage(m("ai.empty"))}
                  </p>
                  {examples.length > 0 ? (
                    <ul className="flex flex-col gap-1">
                      {examples.map((example) => (
                        <li key={example.id}>
                          <button
                            type="button"
                            className="w-full rounded-md border border-border px-3 py-2 text-start text-sm hover:bg-accent focus-visible:focus-ring"
                            onClick={() => handle(intl.formatMessage(example), "chat", [])}
                          >
                            {intl.formatMessage(example)}
                          </button>
                        </li>
                      ))}
                    </ul>
                  ) : null}
                </div>
              ) : null}
              {messages.map((msg) => (
                <MessageView
                  key={msg.seq}
                  message={msg}
                  waiting={waiting}
                  deciding={deciding}
                  onDecide={(call, approve, shell) => void decideCall(call, approve, shell)}
                  onExplain={(line) => handle("/explain", "chat", [], line)}
                />
              ))}
              {outgoing ? (
                <div className="flex justify-end">
                  <p className="max-w-[85%] whitespace-pre-wrap rounded-lg bg-primary-subtle px-3 py-2 text-sm opacity-70">
                    {outgoing}
                  </p>
                </div>
              ) : null}
              {live.draft ? <Markdown text={live.draft} /> : null}
              {live.running ? (
                <p role="status" className="text-muted-foreground text-xs">
                  {live.state === "tool" && live.tool
                    ? intl.formatMessage(m("ai.state.tool"), { tool: live.tool })
                    : intl.formatMessage(m("ai.state.thinking"))}
                </p>
              ) : null}
              {!live.running && live.state === "stopped" ? (
                <p className="text-muted-foreground text-xs">
                  {intl.formatMessage(m("ai.state.stopped"))}
                </p>
              ) : null}
              {streamError ? <Alert tone="danger">{streamError}</Alert> : null}
              {failure ? <Alert tone="danger">{errorMessage(intl, failure)}</Alert> : null}
              {notice ? <p className="text-muted-foreground text-sm">{notice}</p> : null}
              {help ? (
                <ul className="flex flex-col gap-1 text-sm">
                  {commands.map((c) => (
                    <li key={c.name}>
                      <span className="font-mono">/{c.name}</span>{" "}
                      <span className="text-muted-foreground">
                        {intl.formatMessage(c.description)}
                      </span>
                    </li>
                  ))}
                </ul>
              ) : null}
              {docs ? (
                <section
                  className="flex flex-col gap-2"
                  aria-label={intl.formatMessage(m("ai.docs.title"))}
                >
                  <h3 className="font-semibold text-sm">
                    {intl.formatMessage(m("ai.docs.results"), { query: docs.query })}
                  </h3>
                  {docs.hits.length === 0 ? (
                    <p className="text-muted-foreground text-sm">
                      {intl.formatMessage(m("ai.docs.none"))}
                    </p>
                  ) : (
                    <ul className="flex flex-col gap-2">
                      {docs.hits.map((hit) => (
                        <li key={hit.link} className="flex flex-col gap-0.5 text-sm">
                          <a
                            href={hit.link}
                            target="_blank"
                            rel="noreferrer noopener"
                            className="text-primary underline underline-offset-2"
                          >
                            {hit.title}
                          </a>
                          <span className="text-muted-foreground text-xs">{hit.snippet}</span>
                        </li>
                      ))}
                    </ul>
                  )}
                </section>
              ) : null}
              <div ref={end} />
            </div>
          )}
        </div>
        <footer className="flex flex-col gap-2 border-border border-t px-3 py-2">
          {onScreen ? (
            <div className="flex items-center gap-1">
              {/* The badge gives way to the button beside it, so a long name
                is cut short rather than pushing the button out of the panel;
                pointing at it shows the whole name. */}
              <Badge
                variant={withContext ? "accent" : "outline"}
                className="min-w-0 max-w-full shrink"
                title={about}
              >
                <span className="truncate">{about}</span>
              </Badge>
              <Button
                size="sm"
                variant="link"
                className="text-xs"
                aria-pressed={!withContext}
                onClick={() => setWithContext(!withContext)}
              >
                {intl.formatMessage(
                  withContext ? m("ai.context.leaveOut") : m("ai.context.include"),
                )}
              </Button>
            </div>
          ) : null}
          <Composer
            running={busy}
            onSend={(text, mentions) => handle(text, "chat", mentions)}
            onStop={() => void stop()}
          />
        </footer>
      </div>
    </div>
  );
}

/**
 * Whether the module's rest, which words the composer's slash commands as
 * the command bar's, has loaded, or couldn't: the panel then shows without
 * those words rather than not at all.
 */
function useRestSettled(): boolean {
  const loading = useModuleLoading();
  const [settled, setSettled] = useState(false);
  useEffect(() => {
    let current = true;
    const settle = () => {
      if (current) {
        setSettled(true);
      }
    };
    loading.ready("ai").then(settle, settle);
    return () => {
      current = false;
    };
  }, [loading]);
  return settled;
}

/**
 * The local model the assistant waits for: its download as it goes, or,
 * when the download failed, where to see why.
 */
function Preparing({ id, title, failed }: { id: string; title: string; failed?: boolean }) {
  const intl = useIntl();
  if (failed) {
    return (
      <Alert
        tone="warning"
        title={intl.formatMessage(m("ai.preparing.failed.title"), { model: title })}
      >
        {intl.formatMessage(m("ai.preparing.failed"))}{" "}
        <Link to="/ai/models" className="underline">
          {intl.formatMessage(m("ai.preparing.models"))}
        </Link>
      </Alert>
    );
  }
  return (
    <Alert title={intl.formatMessage(m("ai.preparing.title"), { model: title })}>
      <div className="flex flex-col gap-2">
        <span>{intl.formatMessage(m("ai.preparing"))}</span>
        <DownloadBar id={id} title={title} />
      </div>
    </Alert>
  );
}

/** The assistant dock's panel: the conversation, its cards and what it is about, and the person's assistant terminal. */
export default function AssistantPanel(props: AssistantPanelProps) {
  const settled = useRestSettled();
  return (
    <AiMessages fallback={<PanelSkeleton />} optional>
      {settled ? <Panel {...props} /> : <PanelSkeleton />}
    </AiMessages>
  );
}
