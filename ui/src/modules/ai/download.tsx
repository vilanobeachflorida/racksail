import { type IntlShape, useIntl } from "react-intl";
import { Progress } from "@/design/components/ui/display";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { createFormatters } from "@/lib/format";
import { useLiveQuery } from "@/lib/live";
import { m } from "./ids";

type DownloadProgress = Schemas["AiProgress"];

/**
 * A count of bytes for people: "2.4 GB". Memory is counted in binary
 * units, "16 GiB", as everywhere else in the panel.
 */
export function formatBytes(
  intl: IntlShape,
  bytes: number,
  { binary = false }: { binary?: boolean } = {},
): string {
  const units = ["byte", "kilobyte", "megabyte", "gigabyte", "terabyte"] as const;
  let value = bytes;
  let unit = 0;
  while (value >= 1000 && unit < units.length - 1) {
    value /= 1000;
    unit++;
  }
  // Intl's short byte unit is the word ("0 byte"); the panel's sizes read "B".
  if (binary || unit === 0) {
    return createFormatters(intl).bytes(bytes, { binary });
  }
  return intl.formatNumber(value, {
    style: "unit",
    unit: units[unit],
    unitDisplay: "short",
    maximumFractionDigits: value >= 100 ? 0 : 1,
  });
}

/** How far a model's download is, followed as it goes. */
export function useDownloadProgress(id: string, enabled = true) {
  const api = useApi();
  return useLiveQuery<DownloadProgress, DownloadProgress>({
    queryKey: ["ai", "progress", id],
    queryFn: () => unwrap(api.GET("/api/v1/ai/models/{id}/progress", { params: { path: { id } } })),
    enabled,
    stream: {
      url: `/api/v1/ai/models/${encodeURIComponent(id)}/progress/stream`,
      types: ["progress"],
    },
    apply: (_, event) => event.data,
  });
}

/**
 * A model's download as a bar and how much of it is on the server; nothing
 * until its progress is known. The percentage is rounded down, so it reads
 * 100% only once the whole file is there.
 */
export function DownloadBar({
  id,
  title,
  enabled = true,
}: {
  id: string;
  title: string;
  enabled?: boolean;
}) {
  const intl = useIntl();
  const progress = useDownloadProgress(id, enabled);
  if (!enabled || !progress.data) {
    return null;
  }
  return (
    <div className="flex flex-col gap-1">
      <Progress
        value={progress.data.percent}
        aria-label={intl.formatMessage(m("ai.models.progress"), { name: title })}
      />
      <span className="text-muted-foreground text-xs tabular-nums">
        {intl.formatMessage(m("ai.models.progressText"), {
          done: formatBytes(intl, progress.data.bytes),
          size: formatBytes(intl, progress.data.size),
          percent: Math.floor(progress.data.percent),
        })}
      </span>
    </div>
  );
}
