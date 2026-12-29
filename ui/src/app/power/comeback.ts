import { useEffect, useState } from "react";
import type { ApiClient } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { Job } from "@/lib/changes";
import { page } from "../identity/page";

// How often a page that waits for the server asks whether it's there, and
// when it says that something may be wrong, in milliseconds.
const askEvery = 1500;
const lateAfter = 10 * 60_000;
// The codes of the page that waits for the server's disks, and of a job that
// the panel stopped before.
const waiting = "stick.waiting";
const lapsed = "jobs.lapsed";

/** What the panel says while something waits for the server. */
interface Answer {
  /** Whether it does, or the page that says which disks are missing. */
  answers: boolean;
  signedOut: boolean;
  /** Whether the server waits for its disks, as it only does once it started. */
  waits: boolean;
  /** When the server started. */
  startedAt: string | undefined;
  /** The job that has the server stop. */
  job: Job | undefined;
}

/**
 * Asks the panel since when the server runs, and for the job that stops
 * it, if there is one. Other answers than the panel's come from what
 * stands in front of it, or nothing does.
 */
async function answer(api: ApiClient, id: string | undefined): Promise<Answer> {
  const signal = AbortSignal.timeout(5000);
  try {
    const [server, job] = await Promise.all([
      api.GET("/api/v1/core/server", { signal }),
      id ? api.GET("/api/v1/jobs/{id}", { params: { path: { id } }, signal }) : undefined,
    ]);
    const asked = job ? [server, job] : [server];
    const waits = asked.some((a) => (a.error as { code?: string } | undefined)?.code === waiting);
    return {
      answers: waits || asked.every((a) => a.response.status < 500),
      signedOut: asked.some((a) => a.response.status === 401),
      waits,
      startedAt: server.data?.items?.[0]?.status?.startedAt,
      job: job?.data,
    };
  } catch {
    return { answers: false, signedOut: false, waits: false, startedAt: undefined, job: undefined };
  }
}

/**
 * Whether the server started again: it says another time than before, or
 * one after its stop was asked for.
 */
function restarted({ waits, startedAt, job }: Answer, before: string | undefined): boolean {
  return (
    waits ||
    (startedAt !== undefined &&
      (startedAt !== (before ?? startedAt) ||
        (job !== undefined && Date.parse(startedAt) > Date.parse(job.createdAt))))
  );
}

/** How far a stop of the server is, for whoever waits for it to be back. */
export interface Comeback {
  /** Whether the panel stopped answering. */
  away: boolean;
  /** Whether it takes unusually long. */
  late: boolean;
  /** Why there is nothing to wait for, when the job that stops the server failed or was canceled. */
  failed: { error: Job["error"] } | null;
}

/**
 * Waits for the panel to go away and come back, as it does while the
 * server restarts, then loads a path afresh, since the server may be
 * another one by then. A page that slept meanwhile, as on a phone, sees
 * from when the server started that it is back.
 */
export function useComeback(to: string, job?: string): Comeback {
  const api = useApi();
  const [away, setAway] = useState(false);
  const [late, setLate] = useState(false);
  const [failed, setFailed] = useState<Comeback["failed"]>(null);
  useEffect(() => {
    let stopped = false;
    let gone = false;
    let before: string | undefined;
    let timer: ReturnType<typeof setTimeout>;
    const ask = async () => {
      const now = await answer(api, job);
      if (stopped) {
        return;
      }
      if (now.signedOut || restarted(now, before)) {
        page.load(to);
        return;
      }
      // A panel that is back after a while is there again, whatever became
      // of the job, unless it stopped for something else before that began.
      const over = now.job?.state === "failed" || now.job?.state === "canceled";
      if (over && (!gone || now.job?.error?.code === lapsed)) {
        setFailed({ error: now.job?.error });
        return;
      }
      if (now.answers && gone) {
        page.load(to);
        return;
      }
      before ??= now.startedAt;
      if (!now.answers) {
        gone = true;
        setAway(true);
      }
      timer = setTimeout(() => void ask(), askEvery);
    };
    void ask();
    const slow = setTimeout(() => setLate(true), lateAfter);
    return () => {
      stopped = true;
      clearTimeout(timer);
      clearTimeout(slow);
    };
  }, [api, to, job]);
  return { away, late, failed };
}
