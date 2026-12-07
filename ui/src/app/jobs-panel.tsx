import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useEffect, useState } from "react";
import { useIntl } from "react-intl";
import {
  type JobAction,
  type JobActionState,
  JobLog,
  JobsDrawer,
} from "@/design/components/jobs-drawer";
import { useApi } from "@/lib/api/context";
import { cancelJob, getJobLogs, retryJob, streams } from "@/lib/api/operations";
import { appendLogLine, type Job, jobDone, type LogLine } from "@/lib/changes";
import { errorMessage } from "@/lib/errors";
import { upsertById, useLiveEvents } from "@/lib/live";
import { jobLogsKey, jobsKey, useJobs } from "./jobs";

// The drawer loads the first time it opens; the shell keeps the job list,
// which the top bar counts, without it.

/**
 * A job's log: streamed with its progress while the job runs, and read
 * once when it has finished. A stream that starts again sends the lines so
 * far, which the log already has. While the stream waits for a connection
 * the browser can spare, the log is read instead, again every so often.
 */
function LiveJobLog({ job }: { job: Job }) {
  const api = useApi();
  const queryClient = useQueryClient();
  const done = jobDone(job.state);
  const [streamed, setStreamed] = useState<LogLine[]>([]);
  // Whether the stream may have left lines out since it last sent them
  // all, as it does once it connects again.
  const [missed, setMissed] = useState(false);
  const status = useLiveEvents<Job | LogLine>(
    done ? null : streams.job(job.id),
    ["job", "log"],
    (event) => {
      if (event.type === "log") {
        setStreamed((lines) => appendLogLine(lines, event.data as LogLine));
      } else {
        queryClient.setQueryData<Job[]>(jobsKey, (jobs) => upsertById(jobs, event.data as Job));
      }
    },
    (reason) => {
      if (reason === "waiting") {
        void queryClient.invalidateQueries({ queryKey: jobLogsKey(job.id), exact: true });
      } else if (reason === "reconnect") {
        setMissed(false);
      }
    },
  );
  const waiting = !done && status === "waiting";
  // What was read before may be from before the job got further: the log
  // is read again as the stream starts waiting, and once the job ends
  // after the stream left lines out.
  useEffect(() => {
    if (waiting) {
      setMissed(true);
      void queryClient.invalidateQueries({ queryKey: jobLogsKey(job.id), exact: true });
    }
  }, [waiting, job.id, queryClient]);
  useEffect(() => {
    if (done && missed) {
      void queryClient.invalidateQueries({ queryKey: jobLogsKey(job.id), exact: true });
    }
  }, [done, missed, job.id, queryClient]);
  // A finished job's log doesn't change, so it's read once, unless the
  // stream left lines out.
  const reading = waiting || (done && (missed || streamed.length === 0));
  const history = useQuery({
    queryKey: jobLogsKey(job.id),
    queryFn: async () => (await getJobLogs(api, job.id)).lines ?? [],
    enabled: reading,
    staleTime: Number.POSITIVE_INFINITY,
  });
  // Both hold the log from its start; the longer has more of it, so what
  // was read while the stream waited shows until the stream catches up.
  const read = history.data;
  const lines = read && read.length >= streamed.length ? read : streamed;
  return (
    <JobLog
      lines={lines}
      loading={lines.length === 0 && (reading ? history.isPending : status === "connecting")}
      label={job.title}
    />
  );
}

/** The jobs drawer connected to the panel. */
export default function Jobs({
  open,
  onOpenChange,
  focusJob,
  footer,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /** The job the drawer was opened for. */
  focusJob?: string | null;
  /** What goes under the list, such as a link to every job. */
  footer?: ReactNode;
}) {
  const intl = useIntl();
  const api = useApi();
  const queryClient = useQueryClient();
  const jobs = useJobs(open);
  // Each job's cancel or retry in progress, or why the last one failed.
  const [actions, setActions] = useState<Readonly<Record<string, JobActionState>>>({});
  const act = useCallback(
    async (job: Job, action: JobAction) => {
      setActions((all) => ({ ...all, [job.id]: { pending: action } }));
      try {
        const answer =
          action === "cancel" ? await cancelJob(api, job.id) : await retryJob(api, job.id);
        // Canceling answers with the job, retrying with the new one.
        queryClient.setQueryData<Job[]>(jobsKey, (current) => upsertById(current, answer));
        setActions(({ [job.id]: _, ...rest }) => rest);
      } catch (error) {
        setActions((all) => ({
          ...all,
          [job.id]: { error: { action, message: errorMessage(intl, error) } },
        }));
      }
    },
    [api, intl, queryClient],
  );
  return (
    <JobsDrawer
      open={open}
      onOpenChange={onOpenChange}
      jobs={jobs.data ?? []}
      loading={jobs.isPending}
      error={jobs.isError ? jobs.error : undefined}
      onRetryLoad={() => void jobs.refetch()}
      renderLog={(job) => <LiveJobLog job={job} />}
      actions={actions}
      onCancel={(job) => void act(job, "cancel")}
      onRetry={(job) => void act(job, "retry")}
      focusJob={focusJob}
      footer={footer}
    />
  );
}
