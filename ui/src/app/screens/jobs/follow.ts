import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { jobLogsKey } from "@/app/jobs";
import { type ApiClient, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { getJobLogs, streams } from "@/lib/api/operations";
import { appendLogLine, type Job, jobDone, type LogLine } from "@/lib/changes";
import { type LiveStatus, useLiveEvents } from "@/lib/live";

export function getJob(api: ApiClient, id: string): Promise<Job> {
  return unwrap(api.GET("/api/v1/jobs/{id}", { params: { path: { id } } })) as Promise<Job>;
}

export interface FollowedJob {
  job: Job | undefined;
  lines: LogLine[];
  /** Whether the job or its log is still loading. */
  loading: boolean;
  error: unknown;
  /** Reads again what failed to load. */
  retry: () => void;
  status: LiveStatus;
}

/**
 * A job as it runs: its state and progress, and its log line by line, over
 * the job's stream while it runs and read once when it has finished. While
 * the stream waits for a connection the browser can spare, the job and its
 * log are read instead, again every so often.
 */
export function useFollowJob(id: string | undefined): FollowedJob {
  const api = useApi();
  const queryClient = useQueryClient();
  const key = ["jobs", id];
  const logsKey = jobLogsKey(id ?? "");
  const loaded = useQuery({
    queryKey: key,
    queryFn: () => getJob(api, id ?? ""),
    enabled: id !== undefined,
  });
  const [streamed, setStreamed] = useState<LogLine[]>([]);
  // Whether the stream may have left lines out since it last sent them
  // all, as it does once it connects again.
  const [missed, setMissed] = useState(false);
  const job = loaded.data;
  const done = job ? jobDone(job.state) : false;
  const readAgain = () => {
    void queryClient.invalidateQueries({ queryKey: key, exact: true });
    void queryClient.invalidateQueries({ queryKey: logsKey, exact: true });
  };
  // A finished job's stream sends its whole log and ends, so a job that
  // has finished is read instead of followed.
  const status = useLiveEvents<Job | LogLine>(
    id !== undefined && job !== undefined && !done ? streams.job(id) : null,
    ["job", "log"],
    (event) => {
      if (event.type === "log") {
        setStreamed((lines) => appendLogLine(lines, event.data as LogLine));
      } else {
        queryClient.setQueryData<Job>(key, event.data as Job);
      }
    },
    (reason) => {
      if (reason === "waiting") {
        readAgain();
      } else if (reason === "reconnect") {
        setMissed(false);
      }
    },
  );
  const waiting = id !== undefined && job !== undefined && !done && status === "waiting";
  const latest = useRef(readAgain);
  latest.current = readAgain;
  // What was read before may be from before the job got further: it is
  // read again as the stream starts waiting, and the log once the job ends
  // after the stream left lines out.
  useEffect(() => {
    if (waiting) {
      setMissed(true);
      latest.current();
    }
  }, [waiting]);
  useEffect(() => {
    if (done && missed) {
      latest.current();
    }
  }, [done, missed]);
  const reading = id !== undefined && (waiting || (done && (missed || streamed.length === 0)));
  const history = useQuery({
    queryKey: logsKey,
    queryFn: async () => (await getJobLogs(api, id ?? "")).lines ?? [],
    enabled: reading,
    staleTime: Number.POSITIVE_INFINITY,
  });
  // Both hold the log from its start; the longer has more of it, so what
  // was read while the stream waited shows until the stream catches up.
  const read = history.data;
  const lines = read && read.length >= streamed.length ? read : streamed;
  return {
    job,
    lines,
    loading: loaded.isPending || (reading && lines.length === 0 && history.isPending),
    error: loaded.error ?? history.error,
    retry: () => {
      if (loaded.isError) {
        void loaded.refetch();
      }
      if (history.isError) {
        void history.refetch();
      }
    },
    status,
  };
}
