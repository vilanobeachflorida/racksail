import { ExternalLink } from "lucide-react";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import type { Kind } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Badge } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import { EmptyState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useFormat } from "@/lib/format";
import { list, type Migration } from "../api";
import type { Change } from "../change";
import { m } from "../m";
import { useDataWords, useItemWords, useNoteText } from "../shared";

export interface PanelProps {
  mig: Migration;
  kind: Kind;
  change: Change;
  editable: boolean;
}

/** What the source calls its items, and their types, by key. */
function itemsByKey(mig: Migration): Map<string, { title: string; type: string }> {
  const out = new Map<string, { title: string; type: string }>();
  const inv = mig.status?.inventory;
  for (const it of [...list(inv?.items), ...list(inv?.accounts).flatMap((a) => list(a.items))]) {
    out.set(it.key, { title: it.title, type: it.type });
  }
  return out;
}

const importWords = {
  pending: m("migration.import.state.pending"),
  applying: m("migration.import.state.applying"),
  loading: m("migration.import.state.loading"),
  loaded: m("migration.import.state.loaded"),
  failed: m("migration.import.state.failed"),
  rolled_back: m("migration.import.state.rolled_back"),
} as const;

/** How fast copies may read from the source, so it keeps serving meanwhile. */
function Bandwidth({ mig, kind, change, editable }: PanelProps) {
  const intl = useIntl();
  const [kib, setKib] = useState(mig.spec.bandwidthKiB ? String(mig.spec.bandwidthKiB) : "");
  const save = (event: FormEvent) => {
    event.preventDefault();
    const { bandwidthKiB: _, ...spec } = mig.spec;
    const n = Number.parseInt(kib, 10);
    change.update({ title: intl.formatMessage(m("migration.copies.bandwidthChange")) }, kind, mig, {
      ...spec,
      ...(n > 0 ? { bandwidthKiB: n } : {}),
    });
  };
  return (
    <Form onSubmit={save} className="flex flex-wrap items-end gap-3">
      <Field
        label={intl.formatMessage(m("migration.copies.bandwidth"))}
        description={intl.formatMessage(m("migration.copies.bandwidthDescription"))}
        className="max-w-prose"
      >
        <Input
          value={kib}
          disabled={!editable}
          inputMode="numeric"
          placeholder={intl.formatMessage(m("migration.copies.bandwidthNone"))}
          className="max-w-40"
          onChange={(e) => setKib(e.target.value.replace(/\D/g, ""))}
        />
      </Field>
      {editable ? (
        <Button type="submit" variant="outline" disabled={change.busy}>
          {intl.formatMessage(m("migration.copies.bandwidthSave"))}
        </Button>
      ) : null}
    </Form>
  );
}

/** The copies of what comes over, and the imports made from them. */
export function CopiesPanel(props: PanelProps) {
  const { mig } = props;
  const intl = useIntl();
  const format = useFormat();
  const itemWords = useItemWords();
  const dataWords = useDataWords();
  const noteText = useNoteText();
  const items = itemsByKey(mig);
  const transfers = list(mig.status?.transfers);
  const imports = list(mig.status?.imports);
  const stage = mig.status?.stage ?? "new";
  return (
    <div className="mt-4 flex flex-col gap-6">
      {stage !== "finished" ? <Bandwidth {...props} /> : null}
      {transfers.length === 0 ? (
        <EmptyState title={intl.formatMessage(m("migration.copies.empty"))} />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("migration.copies.column.item"))}</TableHead>
              <TableHead>{intl.formatMessage(m("migration.copies.column.data"))}</TableHead>
              <TableHead>{intl.formatMessage(m("migration.copies.column.size"))}</TableHead>
              <TableHead>{intl.formatMessage(m("migration.copies.column.copied"))}</TableHead>
              <TableHead>{intl.formatMessage(m("migration.copies.column.when"))}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {transfers.map((t) => (
              <TableRow key={`${t.item} ${t.data}`}>
                {/* The spaces keep each cell's words apart for screen readers and copying. */}
                <TableCell>
                  <span className="font-medium">{items.get(t.item)?.title ?? t.item}</span>
                  {items.has(t.item) ? (
                    <>
                      {" "}
                      <span className="ms-1 text-muted-foreground text-sm">
                        {itemWords(items.get(t.item)?.type ?? "")}
                      </span>
                    </>
                  ) : null}
                </TableCell>
                <TableCell>
                  {dataWords(t.data, t.method)}{" "}
                  {t.readAs ? (
                    <span className="block text-muted-foreground text-sm">
                      {intl.formatMessage(m("migration.copies.readAs"), { user: t.readAs })}
                    </span>
                  ) : null}
                </TableCell>
                <TableCell>{t.sizeBytes ? format.bytes(t.sizeBytes) : ""}</TableCell>
                <TableCell>
                  {t.error ? (
                    <span className="text-danger">
                      {intl.formatMessage(m("migration.copies.failed"), { error: t.error })}
                    </span>
                  ) : t.inPlace || t.method === "mount" ? null : (
                    intl.formatNumber(t.copied ?? 0)
                  )}{" "}
                  {!t.error && t.unreadable ? (
                    <span className="block text-sm text-warning">
                      {intl.formatMessage(m("migration.copies.unreadable"), {
                        count: t.unreadable,
                        user: t.readAs ?? "",
                      })}
                    </span>
                  ) : null}{" "}
                  {!t.error && t.ownersKept ? (
                    <span className="block text-muted-foreground text-sm">
                      {intl.formatMessage(m("migration.copies.ownersKept"), {
                        count: t.ownersKept,
                      })}
                    </span>
                  ) : null}{" "}
                  {!t.error && t.ownersRefused ? (
                    <span className="block text-sm text-warning">
                      {intl.formatMessage(m("migration.copies.ownersRefused"), {
                        count: t.ownersRefused,
                        owners: intl.formatList(list(t.refusedOwners)),
                      })}
                    </span>
                  ) : null}
                </TableCell>
                <TableCell>{t.syncedAt ? format.dateTime(new Date(t.syncedAt)) : ""}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
      {imports.length > 0 ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("migration.copies.imports"))}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            {imports.map((r) => (
              <div key={r.changeSet} className="flex flex-col gap-1">
                <div className="flex flex-wrap items-center gap-2">
                  <Badge
                    variant={
                      r.state === "loaded" ? "success" : r.state === "failed" ? "danger" : "neutral"
                    }
                  >
                    {intl.formatMessage(importWords[r.state])}
                  </Badge>
                  {/* A home server's import brings the server's own items, with no accounts. */}
                  {Object.keys(r.accounts ?? {}).length > 0 || list(r.serverItems).length === 0 ? (
                    <span>
                      {intl.formatMessage(m("migration.copies.importAccounts"), {
                        count: Object.keys(r.accounts ?? {}).length,
                      })}
                    </span>
                  ) : null}
                  {list(r.serverItems).length > 0 ? (
                    <span>
                      {intl.formatMessage(m("migration.copies.importItems"), {
                        count: list(r.serverItems).length,
                      })}
                    </span>
                  ) : null}
                  <span className="text-muted-foreground text-sm">
                    {format.dateTime(new Date(r.at))}
                  </span>
                </div>
                {r.error ? <p className="text-danger text-sm">{r.error}</p> : null}
                {list(r.skipped).map((s) => (
                  <p key={s.key} className="text-muted-foreground text-sm">
                    {intl.formatMessage(m("migration.copies.skipped"), {
                      key: items.get(s.key)?.title ?? s.key,
                      reason: s.reason,
                    })}
                  </p>
                ))}
                {list(r.notes).map((n) => (
                  <p key={`${n.key} ${n.code}`} className="text-sm text-warning">
                    {intl.formatMessage(m("migration.copies.note"), {
                      key: items.get(n.key)?.title ?? n.key,
                      note: noteText(n),
                    })}
                  </p>
                ))}
              </div>
            ))}
          </CardContent>
        </Card>
      ) : null}
    </div>
  );
}

/** Where each imported site can be seen before its domain moves. */
export function PreviewsPanel({ mig }: { mig: Migration }) {
  const intl = useIntl();
  const previews = list(mig.status?.previews);
  if (previews.length === 0) {
    return (
      <EmptyState className="mt-4" title={intl.formatMessage(m("migration.previews.empty"))} />
    );
  }
  return (
    <div className="mt-4 flex flex-col gap-4">
      <p className="max-w-prose text-muted-foreground">
        {intl.formatMessage(m("migration.previews.description"))}
      </p>
      <ul className="flex flex-col gap-2">
        {previews.map((p) => (
          <li key={p.item} className="flex flex-wrap items-center gap-3">
            <span className="font-medium">{p.domain}</span>
            <a
              href={p.url}
              target="_blank"
              rel="noreferrer noopener"
              className="inline-flex items-center gap-1 text-primary underline-offset-4 hover:underline"
            >
              {p.url.replace(/^https:\/\//, "")}
              <ExternalLink aria-hidden="true" className="size-4" />
              <span className="sr-only">
                {intl.formatMessage(m("migration.previews.open"), { domain: p.domain })}
              </span>
            </a>
            {list(p.hosts).length > 1 ? (
              <span className="text-muted-foreground text-sm">
                {intl.formatMessage(m("migration.previews.others"), {
                  hosts: intl.formatList(list(p.hosts).slice(1)),
                })}
              </span>
            ) : null}
          </li>
        ))}
      </ul>
    </div>
  );
}
