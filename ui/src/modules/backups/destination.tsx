import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { Eraser, LockOpen, ShieldCheck, Trash2 } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { deleteResource, runAction } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { EmptyState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { codedText } from "@/lib/coded";
import { useFormat } from "@/lib/format";
import {
  base,
  type DestinationSpec,
  type DestinationStatus,
  kindNames,
  list,
  useOne,
  useTests,
} from "./api";
import { DestinationState } from "./destinations";
import { m } from "./ids";
import {
  BackupsScreen,
  Fact,
  Facts,
  Gate,
  PathText,
  ScreenHeader,
  Section,
  TestDot,
  typeMessages,
  useBackupsChange,
} from "./parts";
import { TestTable } from "./tests";

function DestinationScreen() {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const navigate = useNavigate();
  const allowed = usePermission();
  const { id } = useParams({ strict: false }) as { id?: string };
  const destination = useOne<DestinationSpec, DestinationStatus>(kindNames.destination, id);
  const tests = useTests(id);
  const change = useBackupsChange();
  const d = destination.item;
  const kind = destination.kind;
  const action = (name: "check" | "prune" | "unlock", title: string, description: string) =>
    kind && d
      ? change.launch({
          title,
          description,
          keep: name === "unlock",
          send: (options) => runAction(api, kind, d.id, name, undefined, options),
          onApplied: () => void tests.refetch(),
        })
      : undefined;
  return (
    <Gate
      pending={destination.pending}
      error={destination.error}
      failed={intl.formatMessage(m("backups.dest.failed"))}
      onRetry={() => void destination.refetch()}
    >
      {d && kind ? (
        <div className="mx-auto flex max-w-6xl flex-col gap-6">
          <ScreenHeader
            title={d.spec.name}
            description={d.spec.description || intl.formatMessage(typeMessages[d.spec.type])}
            back={{
              to: `${base}/destinations`,
              label: intl.formatMessage(m("backups.destinations.title")),
            }}
            badges={<DestinationState destination={d} />}
            actions={
              <>
                {allowed("backups.destination.unlock") ? (
                  <Button
                    variant="outline"
                    onClick={() =>
                      action(
                        "unlock",
                        intl.formatMessage(m("backups.dest.unlockTitle"), { name: d.spec.name }),
                        intl.formatMessage(m("backups.dest.unlockHelp")),
                      )
                    }
                  >
                    <LockOpen aria-hidden="true" />
                    {intl.formatMessage(m("backups.dest.unlock"))}
                  </Button>
                ) : null}
                {allowed("backups.destination.prune") ? (
                  <Button
                    variant="outline"
                    onClick={() =>
                      action(
                        "prune",
                        intl.formatMessage(m("backups.dest.pruneTitle"), { name: d.spec.name }),
                        intl.formatMessage(m("backups.dest.pruneHelp")),
                      )
                    }
                  >
                    <Eraser aria-hidden="true" />
                    {intl.formatMessage(m("backups.dest.prune"))}
                  </Button>
                ) : null}
                {allowed("backups.destination.delete") ? (
                  <Button
                    aria-haspopup="dialog"
                    variant="outline"
                    onClick={() =>
                      change.launch({
                        title: intl.formatMessage(m("backups.dest.deleteTitle"), {
                          name: d.spec.name,
                        }),
                        description: intl.formatMessage(m("backups.dest.deleteHelp")),
                        confirmText: d.spec.name,
                        send: (options) =>
                          deleteResource(api, kind, d.id, d.resource.revision, options),
                        onApplied: () => void navigate({ to: `${base}/destinations` }),
                      })
                    }
                  >
                    <Trash2 aria-hidden="true" />
                    {intl.formatMessage(m("backups.dest.delete"))}
                  </Button>
                ) : null}
                {allowed("backups.destination.check") ? (
                  <Button
                    onClick={() =>
                      action(
                        "check",
                        intl.formatMessage(m("backups.dest.checkTitle"), { name: d.spec.name }),
                        intl.formatMessage(m("backups.dest.checkHelp")),
                      )
                    }
                  >
                    <ShieldCheck aria-hidden="true" />
                    {intl.formatMessage(m("backups.dest.check"))}
                  </Button>
                ) : null}
              </>
            }
          />
          {d.status?.message && d.status.phase === "failed" ? (
            <Alert tone="danger" title={intl.formatMessage(m("backups.dest.failedState"))}>
              {codedText(intl, d.status)}
            </Alert>
          ) : null}
          <Facts label={intl.formatMessage(m("backups.dest.facts"))}>
            <Fact label={intl.formatMessage(m("backups.dest.location"))}>
              {d.status?.location ? <PathText path={d.status.location} /> : f.none}
            </Fact>
            <Fact label={intl.formatMessage(m("backups.col.size"))}>
              {d.status?.sizeBytes ? f.bytes(d.status.sizeBytes) : f.none}
            </Fact>
            <Fact label={intl.formatMessage(m("backups.dest.snapshots"))}>
              {f.number(d.status?.snapshots ?? 0)}
            </Fact>
            <Fact label={intl.formatMessage(m("backups.col.lastBackup"))}>
              {d.status?.lastBackup ? f.dateTime(new Date(d.status.lastBackup)) : f.none}
            </Fact>
            <Fact label={intl.formatMessage(m("backups.dest.lastPrune"))}>
              {d.status?.lastPrune ? f.dateTime(new Date(d.status.lastPrune)) : f.none}
            </Fact>
            <Fact label={intl.formatMessage(m("backups.dest.key"))}>{d.status?.key ?? f.none}</Fact>
            <Fact label={intl.formatMessage(m("backups.dest.limitsShort"))}>
              {d.spec.uploadKiB || d.spec.downloadKiB
                ? intl.formatMessage(m("backups.dest.limitsValue"), {
                    up: d.spec.uploadKiB
                      ? f.bytes(d.spec.uploadKiB * 1024, { perSecond: true, binary: true })
                      : f.none,
                    down: d.spec.downloadKiB
                      ? f.bytes(d.spec.downloadKiB * 1024, { perSecond: true, binary: true })
                      : f.none,
                  })
                : intl.formatMessage(m("backups.dest.noLimits"))}
            </Fact>
            <Fact label={intl.formatMessage(m("backups.dest.restic"))}>
              {d.status?.restic ?? f.none}
            </Fact>
          </Facts>
          <Section
            title={intl.formatMessage(m("backups.dest.tests"))}
            description={intl.formatMessage(m("backups.dest.testsHelp"))}
            actions={
              <span className="flex flex-wrap gap-4">
                <TestDot test={d.status?.check} />
                <TestDot test={d.status?.test} />
              </span>
            }
          >
            {list(tests.data?.tests).length === 0 ? (
              <EmptyState
                icon={ShieldCheck}
                title={intl.formatMessage(m("backups.tests.empty"))}
                description={intl.formatMessage(m("backups.tests.emptyHelp"))}
              />
            ) : (
              <TestTable
                tests={list(tests.data?.tests)}
                label={intl.formatMessage(m("backups.dest.tests"))}
              />
            )}
          </Section>
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("backups.dest.points"))}{" "}
            <Link
              to={`${base}/restore?source=backup`}
              className="text-primary hover:underline focus-visible:focus-ring"
            >
              {intl.formatMessage(m("backups.dest.browse"))}
            </Link>
          </p>
          {change.dialog}
        </div>
      ) : null}
    </Gate>
  );
}

export default function BackupsDestination() {
  return (
    <BackupsScreen>
      <DestinationScreen />
    </BackupsScreen>
  );
}
