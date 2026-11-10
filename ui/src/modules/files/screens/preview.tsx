import { Download, ExternalLink, Pencil } from "lucide-react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Sheet, SheetContent, SheetDescription, SheetTitle } from "@/design/components/ui/dialog";
import { useFormat } from "@/lib/format";
import { downloadUrl, type Entry, previewKind } from "../api";
import { m } from "../parts";

/**
 * A file shown beside the list: an image, a video, audio, or a link to a
 * PDF, which the browser shows from the panel without running anything of
 * the file's.
 */
export function Preview({
  account,
  entry,
  onClose,
  onEdit,
}: {
  account: string;
  entry: Entry;
  onClose: () => void;
  onEdit: () => void;
}) {
  const intl = useIntl();
  const format = useFormat();
  const kind = previewKind(entry.name);
  const src = downloadUrl(account, entry.path, true);
  return (
    <Sheet open onOpenChange={(open) => !open && onClose()}>
      <SheetContent side="end" className="flex w-full flex-col gap-4 sm:max-w-xl">
        <SheetTitle className="break-all">{entry.name}</SheetTitle>
        <SheetDescription>
          {intl.formatMessage(m("files.preview.about"), {
            size: format.bytes(entry.size, { binary: true }),
            when: format.dateTime(new Date(entry.modTime)),
          })}
        </SheetDescription>
        <div className="flex min-h-0 flex-1 items-center justify-center overflow-auto rounded-md border border-border bg-muted p-2">
          {kind === "image" ? (
            <img src={src} alt={entry.name} className="max-h-full max-w-full object-contain" />
          ) : kind === "video" ? (
            // biome-ignore lint/a11y/useMediaCaption: a person's own video has no captions to give.
            <video src={src} controls className="max-h-full max-w-full" aria-label={entry.name} />
          ) : kind === "audio" ? (
            // biome-ignore lint/a11y/useMediaCaption: a person's own recording has no captions to give.
            <audio src={src} controls aria-label={entry.name} />
          ) : (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("files.preview.none"))}
            </p>
          )}
        </div>
        <div className="flex flex-wrap gap-2">
          {kind === "pdf" ? (
            <Button asChild>
              <a href={src} target="_blank" rel="noreferrer noopener">
                <ExternalLink aria-hidden="true" />
                {intl.formatMessage(m("files.preview.openPdf"))}
              </a>
            </Button>
          ) : null}
          <Button variant="outline" asChild>
            <a href={downloadUrl(account, entry.path)} download={entry.name}>
              <Download aria-hidden="true" />
              {intl.formatMessage(m("files.action.download"))}
            </a>
          </Button>
          <Button variant="ghost" onClick={onEdit}>
            <Pencil aria-hidden="true" />
            {intl.formatMessage(m("files.preview.openInEditor"))}
          </Button>
        </div>
      </SheetContent>
    </Sheet>
  );
}
