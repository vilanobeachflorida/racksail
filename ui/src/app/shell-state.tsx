import { createContext, type ReactNode, useCallback, useContext, useMemo, useState } from "react";
import { safeStorage } from "@/design/theme/prefs";
import { useMediaQuery } from "@/lib/media";
import type { AssistantContribution, AssistantJob } from "@/modules/types";
import { isOn, useModuleStates } from "./modules";
import { OnScreenProvider } from "./on-screen";

/** The dock's width as a share of the window, which people can drag. */
export const dockLimits = { min: 0.2, max: 0.5, initial: 1 / 3 };
const dockKey = "racksail.shell.dock";
const sidebarKey = "racksail.shell.sidebar";

/**
 * Screens at least this wide show the assistant beside the content, which
 * keeps enough room next to the sidebar; narrower ones show it in a sheet.
 */
export const dockQuery = "(min-width: 75rem)";

interface DockState {
  open: boolean;
  width: number;
}

function loadDock(): DockState {
  try {
    const raw = safeStorage()?.getItem(dockKey);
    const parsed = raw ? (JSON.parse(raw) as Partial<DockState>) : {};
    const width = typeof parsed.width === "number" ? parsed.width : dockLimits.initial;
    return {
      open: parsed.open !== false,
      width: Math.min(dockLimits.max, Math.max(dockLimits.min, width)),
    };
  } catch {
    return { open: true, width: dockLimits.initial };
  }
}

function loadHidden(): boolean {
  try {
    return safeStorage()?.getItem(sidebarKey) === "hidden";
  } catch {
    return false;
  }
}

/** A question for the assistant, as the shell hands it to the assistant's panel. */
export interface AssistantQuestion {
  text: string;
  /** Changes with each ask, even of the same question again. */
  id: number;
  /** What it is about, when that was copied from the panel, such as log lines. */
  excerpt?: string;
  /** What it asks the assistant to do; a command when left out. */
  job?: AssistantJob;
}

export interface ShellState {
  commandOpen: boolean;
  setCommandOpen: (open: boolean) => void;
  jobsOpen: boolean;
  setJobsOpen: (open: boolean) => void;
  /** The job the jobs drawer was opened to show, which it expands and scrolls to. */
  focusedJob: string | null;
  /** Opens the jobs drawer on one job, such as the one applying a change. */
  showJob: (id: string) => void;
  shortcutsOpen: boolean;
  setShortcutsOpen: (open: boolean) => void;
  /**
   * Whether the documentation's search shows, the text it opened with, and
   * what focus goes back to when it closes.
   */
  docsOpen: boolean;
  docsQuery: string;
  docsReturn: HTMLElement | null;
  setDocsOpen: (open: boolean) => void;
  /**
   * Opens the documentation's search, looking for the text given, such as
   * what the command bar has; focus goes back to the element given when it
   * closes, such as the button of the menu it was opened from.
   */
  searchDocs: (query?: string, returnTo?: HTMLElement | null) => void;
  /** Whether the navigation shows over the page, in windows too narrow for the sidebar. */
  navOpen: boolean;
  setNavOpen: (open: boolean) => void;
  /** Whether someone hid the sidebar, which their browser keeps. */
  navHidden: boolean;
  setNavHidden: (hidden: boolean) => void;
  /** The assistant module's contribution, while the module is on. */
  assistant: AssistantContribution | null;
  /** Whether the assistant shows beside the content rather than in a sheet. */
  docked: boolean;
  /** Whether the assistant is showing, in the dock or in the sheet. */
  assistantOpen: boolean;
  setAssistantOpen: (open: boolean) => void;
  /** The dock's width as a share of the window. */
  dockWidth: number;
  setDockWidth: (share: number) => void;
  /**
   * A question from the command bar for the assistant, and a counter that
   * changes with each ask, with what it is about when that was copied from
   * the panel, such as log lines, and what it asks the assistant to do when
   * that isn't a command, such as drafting a workflow.
   */
  question: AssistantQuestion | null;
  ask: (text: string, excerpt?: string, job?: AssistantJob) => void;
}

const ShellContext = createContext<ShellState | null>(null);

/** The state of the shell's drawers, dialogs and assistant dock. */
export function ShellStateProvider({
  assistant,
  children,
}: {
  assistant: AssistantContribution | null;
  children: ReactNode;
}) {
  const states = useModuleStates();
  const available = assistant && isOn(states, "ai") ? assistant : null;
  const docked = useMediaQuery(dockQuery);
  const [commandOpen, setCommandOpen] = useState(false);
  const [jobsOpen, setJobsOpenState] = useState(false);
  const [focusedJob, setFocusedJob] = useState<string | null>(null);
  const setJobsOpen = useCallback((open: boolean) => {
    setJobsOpenState(open);
    if (!open) {
      setFocusedJob(null);
    }
  }, []);
  const showJob = useCallback((id: string) => {
    setFocusedJob(id);
    setJobsOpenState(true);
  }, []);
  const [shortcutsOpen, setShortcutsOpen] = useState(false);
  const [docs, setDocs] = useState<{ open: boolean; query: string; returnTo: HTMLElement | null }>({
    open: false,
    query: "",
    returnTo: null,
  });
  const [navOpen, setNavOpen] = useState(false);
  const [navHidden, setNavHiddenState] = useState(loadHidden);
  const setNavHidden = useCallback((hidden: boolean) => {
    setNavHiddenState(hidden);
    try {
      safeStorage()?.setItem(sidebarKey, hidden ? "hidden" : "shown");
    } catch {
      // It stays that way for this visit.
    }
  }, []);
  const [dock, setDock] = useState<DockState>(loadDock);
  // The sheet covers most of a phone's screen, so it opens only when asked
  // for and isn't remembered; the dock stays as it was left.
  const [sheetOpen, setSheetOpen] = useState(false);
  const [question, setQuestion] = useState<AssistantQuestion | null>(null);

  const saveDock = useCallback((next: DockState) => {
    setDock(next);
    try {
      safeStorage()?.setItem(dockKey, JSON.stringify(next));
    } catch {
      // The dock keeps its size for this visit.
    }
  }, []);

  const value = useMemo<ShellState>(() => {
    const setAssistantOpen = (open: boolean) => {
      if (docked) {
        saveDock({ ...dock, open });
      } else {
        setSheetOpen(open);
      }
    };
    return {
      commandOpen,
      setCommandOpen,
      jobsOpen,
      setJobsOpen,
      focusedJob,
      showJob,
      shortcutsOpen,
      setShortcutsOpen,
      docsOpen: docs.open,
      docsQuery: docs.query,
      docsReturn: docs.returnTo,
      setDocsOpen: (open) => setDocs((d) => ({ ...d, open })),
      searchDocs: (query = "", returnTo = null) => setDocs({ open: true, query, returnTo }),
      navOpen,
      setNavOpen,
      navHidden,
      setNavHidden,
      assistant: available,
      docked,
      assistantOpen: available !== null && (docked ? dock.open : sheetOpen),
      setAssistantOpen,
      dockWidth: dock.width,
      setDockWidth: (share) =>
        saveDock({ ...dock, width: Math.min(dockLimits.max, Math.max(dockLimits.min, share)) }),
      question,
      ask: (text, excerpt, job) => {
        setQuestion((q) => ({
          text,
          id: (q?.id ?? 0) + 1,
          ...(excerpt ? { excerpt } : {}),
          ...(job ? { job } : {}),
        }));
        setAssistantOpen(true);
      },
    };
  }, [
    commandOpen,
    jobsOpen,
    setJobsOpen,
    focusedJob,
    showJob,
    shortcutsOpen,
    docs,
    navOpen,
    navHidden,
    setNavHidden,
    available,
    docked,
    dock,
    sheetOpen,
    saveDock,
    question,
  ]);
  return (
    <ShellContext value={value}>
      <OnScreenProvider>{children}</OnScreenProvider>
    </ShellContext>
  );
}

export function useShell(): ShellState {
  const value = useContext(ShellContext);
  if (!value) {
    throw new Error("useShell needs a ShellStateProvider above it");
  }
  return value;
}
