import { type ReactNode, useId } from "react";
import { useIntl } from "react-intl";
import { type Kind, resourceTitle } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Switch } from "@/design/components/ui/choice";
import { Badge } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import { useFormat } from "@/lib/format";
import { asISO, list } from "../api";
import { m } from "../m";
import type { Draft } from "../screens/new";

function Row({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="grid grid-cols-1 gap-1 py-2 sm:grid-cols-[12rem_1fr] sm:gap-4">
      <dt className="text-muted-foreground text-sm">{label}</dt>
      <dd className="min-w-0 text-sm">{children}</dd>
    </div>
  );
}

/**
 * The last step of a new machine: everything it will have, whether its
 * settings are kept as a template too, and the preview of the change that
 * makes it.
 */
export function ReviewStep({
  kinds,
  isoKind,
  draft,
  template,
  canSaveTemplate,
  templateTaken,
  onTemplate,
  busy,
  onBack,
  onCreate,
}: {
  kinds: readonly Kind[];
  isoKind: Kind;
  draft: Draft;
  template: { save: boolean; name: string };
  canSaveTemplate: boolean;
  templateTaken: boolean;
  onTemplate: (template: { save: boolean; name: string }) => void;
  busy: boolean;
  onBack: (() => void) | undefined;
  onCreate: () => void;
}) {
  const intl = useIntl();
  const f = useFormat();
  const switchId = useId();
  const isos = useResourceList(isoKind);
  const accountKind = kinds.find((k) => k.name === "core.account");
  const accounts = useResourceList(draft.owner.level === "account" ? accountKind : undefined);
  const account = (accounts.data?.items ?? []).find((a) => a.id === draft.owner.id);
  const accountName = account && accountKind ? resourceTitle(accountKind, account) : undefined;
  const s = draft.spec;
  const vm = s.type === "vm";
  const isoName = (id: string) =>
    (isos.data?.items ?? []).map(asISO).find((i) => i.id === id)?.spec.name ?? id;
  const c = s.cloudInit;
  const origin = draft.origin;
  const from =
    origin.kind === "template"
      ? intl.formatMessage(m("vms.review.fromTemplate"), { template: origin.title })
      : origin.kind === "clone"
        ? s.source.snapshot
          ? intl.formatMessage(m("vms.review.fromCloneSnapshot"), {
              machine: origin.title,
              snapshot: s.source.snapshot,
            })
          : intl.formatMessage(m("vms.review.fromClone"), { machine: origin.title })
        : origin.kind === "import"
          ? intl.formatMessage(m("vms.review.fromImport"), { count: list(s.source.disks).length })
          : intl.formatMessage(m("vms.review.fromBackup"), { file: s.source.backup ?? "" });
  const nameBad = template.save && (template.name.trim() === "" || templateTaken);
  return (
    <div className="flex flex-col gap-6">
      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m("vms.review.title"), { name: s.name })}</CardTitle>
          <CardDescription>{intl.formatMessage(m("vms.review.help"))}</CardDescription>
        </CardHeader>
        <CardContent>
          <dl className="divide-y divide-border">
            <Row label={intl.formatMessage(m("vms.review.kind"))}>
              <Badge variant="outline">
                {intl.formatMessage(vm ? m("vms.type.vm") : m("vms.type.container"))}
              </Badge>
            </Row>
            <Row label={intl.formatMessage(m("vms.review.from"))}>{from}</Row>
            {s.source.type === "image" ? (
              <Row label={intl.formatMessage(m("vms.review.image"))}>
                <code className="font-mono text-xs">{s.source.image ?? ""}</code>
              </Row>
            ) : null}
            <Row label={intl.formatMessage(m("vms.review.owner"))}>
              {draft.owner.level === "account"
                ? (accountName ?? draft.owner.id ?? "")
                : intl.formatMessage(m("vms.wizard.ownerServer"))}
            </Row>
            <Row label={intl.formatMessage(m("vms.review.size"))}>
              {intl.formatMessage(m("vms.review.sizeValue"), {
                cpus: s.cpus,
                memory: f.bytes(s.memoryMB * 1048576, { binary: true }),
              })}
            </Row>
            <Row label={intl.formatMessage(m("vms.overview.disks"))}>
              <ul className="flex flex-col gap-1">
                {list(s.disks).map((d) => (
                  <li key={d.name}>
                    {intl.formatMessage(m("vms.overview.disk"), {
                      name: d.name,
                      size: f.bytes(d.sizeGB * 1073741824, { binary: true }),
                    })}
                  </li>
                ))}
              </ul>
            </Row>
            <Row label={intl.formatMessage(m("vms.overview.networks"))}>
              {list(s.networks).length === 0 ? (
                <span className="text-muted-foreground">
                  {intl.formatMessage(m("vms.overview.noNetworks"))}
                </span>
              ) : (
                <ul className="flex flex-col gap-1">
                  {list(s.networks).map((n) => (
                    <li key={n.name}>
                      {intl.formatMessage(m("vms.review.nic"), {
                        name: n.name,
                        mode: intl.formatMessage(m(`vms.network.${n.mode}`)),
                      })}
                    </li>
                  ))}
                </ul>
              )}
            </Row>
            {vm ? (
              <Row label={intl.formatMessage(m("vms.overview.firmware"))}>
                {intl.formatList(
                  [
                    intl.formatMessage(
                      s.firmware?.type === "bios"
                        ? m("vms.overview.firmwareBios")
                        : s.firmware?.secureBoot
                          ? m("vms.overview.firmwareSecure")
                          : m("vms.overview.firmwareUefi"),
                    ),
                    ...(s.firmware?.tpm ? [intl.formatMessage(m("vms.overview.tpm"))] : []),
                  ],
                  { type: "conjunction" },
                )}
              </Row>
            ) : null}
            {list(s.media).length > 0 ? (
              <Row label={intl.formatMessage(m("vms.devices.media"))}>
                <ul className="flex flex-col gap-1">
                  {list(s.media).map((md) => (
                    <li key={md.iso}>
                      {md.boot
                        ? intl.formatMessage(m("vms.review.bootsFrom"), { iso: isoName(md.iso) })
                        : isoName(md.iso)}
                    </li>
                  ))}
                </ul>
              </Row>
            ) : null}
            {c && s.source.type === "image" ? (
              <>
                <Row label={intl.formatMessage(m("vms.review.user"))}>
                  {c.user ? (
                    <code className="font-mono text-xs">{c.user}</code>
                  ) : (
                    intl.formatMessage(m("vms.review.defaultUser"))
                  )}
                </Row>
                <Row label={intl.formatMessage(m("vms.review.setup"))}>
                  {intl.formatMessage(m("vms.review.setupValue"), {
                    keys: list(c.sshKeys).length,
                    packages: list(c.packages).length,
                  })}
                </Row>
              </>
            ) : null}
            <Row label={intl.formatMessage(m("vms.review.start"))}>
              {intl.formatMessage(
                s.state === "running" ? m("vms.review.startNow") : m("vms.review.startLater"),
              )}
            </Row>
            <Row label={intl.formatMessage(m("vms.overview.autostart"))}>
              {s.autostart?.enabled
                ? intl.formatMessage(m("vms.overview.autostartOn"), {
                    order: s.autostart.order ?? 0,
                  })
                : intl.formatMessage(m("vms.overview.autostartOff"))}
            </Row>
          </dl>
        </CardContent>
      </Card>
      {canSaveTemplate ? (
        <Card>
          <CardContent className="flex flex-col gap-4">
            <div className="flex items-start gap-3">
              <Switch
                id={switchId}
                checked={template.save}
                onCheckedChange={(save) => onTemplate({ ...template, save })}
              />
              <div className="flex flex-col gap-0.5">
                <Label htmlFor={switchId}>{intl.formatMessage(m("vms.review.saveTemplate"))}</Label>
                <p className="text-muted-foreground text-xs">
                  {intl.formatMessage(m("vms.review.saveTemplateHelp"))}
                </p>
              </div>
            </div>
            {template.save ? (
              <Field
                label={intl.formatMessage(m("vms.review.templateName"))}
                error={
                  nameBad
                    ? intl.formatMessage(
                        templateTaken
                          ? m("vms.review.templateTaken")
                          : m("vms.review.templateNameBad"),
                      )
                    : undefined
                }
                className="max-w-sm"
              >
                <Input
                  value={template.name}
                  onChange={(e) => onTemplate({ ...template, name: e.target.value })}
                />
              </Field>
            ) : null}
          </CardContent>
        </Card>
      ) : null}
      <div className="flex justify-between gap-2">
        {onBack ? (
          <Button variant="outline" onClick={onBack}>
            {intl.formatMessage(m("vms.wizard.back"))}
          </Button>
        ) : (
          <span />
        )}
        <Button onClick={onCreate} busy={busy} disabled={nameBad}>
          {intl.formatMessage(m("vms.review.create"))}
        </Button>
      </div>
    </div>
  );
}
