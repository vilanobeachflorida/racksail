import { Link } from "@tanstack/react-router";
import { Download } from "lucide-react";
import { type ReactNode, useId, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import {
  Alert,
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { toast } from "@/design/components/ui/toaster";
import { useApi } from "@/lib/api/context";
import { codedText } from "@/lib/coded";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import { messages } from "../messages";
import { isOn, useModuleStates, usePermission } from "../modules";
import { ScreenMessages } from "../screens/catalog";
import { saveBlob } from "../settings/live";
import { downloadCopy, type Stick, stickUpdatePermission, useStick } from "./api";
import { FirstData, MoveData } from "./data";
import { LoginForm } from "./login";
import { m } from "./messages";
import { TurnOnButton } from "./pools";
import { SpareStick } from "./spare";
import { type Restart, Waiting } from "./waiting";

const here = "/settings/usb-stick";

const linkClasses =
  "rounded-sm text-primary underline-offset-4 hover:underline focus-visible:focus-ring";

function Section({
  title,
  description,
  children,
}: {
  title: string;
  description?: string;
  children: ReactNode;
}) {
  const id = useId();
  return (
    <Card aria-labelledby={id}>
      <CardHeader>
        <CardTitle id={id}>{title}</CardTitle>
        {description ? <CardDescription>{description}</CardDescription> : null}
      </CardHeader>
      <CardContent className="flex flex-col gap-4">{children}</CardContent>
    </Card>
  );
}

/** Where the server's own data is: the pool that has it, and moving it to another. */
function Data({ stick, canChange }: { stick: Stick; canChange: boolean }) {
  const intl = useIntl();
  const [restart, setRestart] = useState<Restart | null>(null);
  const st = stick.status;
  const pool = st?.pool ?? "";
  if (st?.data !== "pool") {
    return canChange ? (
      <FirstData stick={stick} to={here} />
    ) : (
      <p className="text-sm">{intl.formatMessage(m("stick.dataNone"))}</p>
    );
  }
  if (restart) {
    return <Waiting restart={restart} to={here} onAgain={() => setRestart(null)} />;
  }
  return (
    <>
      <p className="text-sm">
        {st.poolId
          ? intl.formatMessage(m("stick.dataKeptLink"), {
              pool,
              link: (chunks: ReactNode[]) => (
                <Link key="pool" to={`/storage/pools/${st.poolId}`} className={linkClasses}>
                  {chunks}
                </Link>
              ),
            })
          : intl.formatMessage(m("stick.dataKept"), { pool })}
      </p>
      {st.degraded ? (
        <Alert tone="warning" title={intl.formatMessage(m("stick.dataDegraded"), { pool })}>
          {intl.formatMessage(m("stick.dataDegradedHelp"))}
        </Alert>
      ) : null}
      {st.moveProblem ? (
        <Alert tone="danger" title={intl.formatMessage(m("stick.moveFailed"))}>
          {st.moveProblem}
        </Alert>
      ) : null}
      {canChange ? (
        <Collapsible>
          <CollapsibleTrigger>{intl.formatMessage(m("stick.movePool"))}</CollapsibleTrigger>
          <CollapsibleContent className="flex flex-col gap-6 pt-4">
            <MoveData stick={stick} onRestart={setRestart} />
          </CollapsibleContent>
        </Collapsible>
      ) : null}
    </>
  );
}

/** Whether the stick is there, and which image the server started from it. */
function State({ stick }: { stick: Stick }) {
  const intl = useIntl();
  const st = stick.status;
  return (
    <>
      {st?.present ? (
        <p className="text-sm">{intl.formatMessage(m("stick.presentHelp"))}</p>
      ) : (
        <Alert tone="warning" title={intl.formatMessage(m("stick.away"))}>
          {intl.formatMessage(m(st?.pending ? "stick.awayPending" : "stick.awayHelp"))}
        </Alert>
      )}
      <p className="text-sm">
        {intl.formatMessage(m("stick.running"), {
          image: st?.image ?? "",
          link: (chunks: ReactNode[]) => (
            <Link key="updates" to="/settings/updates" className={linkClasses}>
              {chunks}
            </Link>
          ),
        })}
      </p>
    </>
  );
}

/** The copy of the panel's settings on the stick, and one to keep somewhere else. */
function Copies({ stick, canChange }: { stick: Stick; canChange: boolean }) {
  const intl = useIntl();
  const api = useApi();
  const f = useFormat();
  const on = isOn(useModuleStates(), "backups");
  const [busy, setBusy] = useState(false);
  const st = stick.status;
  // Without Backups, or its key, there is nothing to encrypt a copy with.
  const noKey = on && st?.copyProblem?.code === "backups.no_key";
  const download = async () => {
    setBusy(true);
    try {
      const { name, file } = await downloadCopy(api);
      saveBlob(name, file);
    } catch (error) {
      toast.error(intl.formatMessage(m("stick.copyDownloadFailed")), {
        description: errorMessage(intl, error),
      });
    } finally {
      setBusy(false);
    }
  };
  return (
    <>
      {st?.copyProblem ? (
        <Alert
          tone="warning"
          title={intl.formatMessage(m("stick.copyProblem"))}
          actions={
            !canChange ? null : !on ? (
              <TurnOnButton module="backups" label={m("stick.backupsTurnOn")} size="sm" />
            ) : noKey ? (
              <Button asChild size="sm">
                <Link to="/backups/key">{intl.formatMessage(m("stick.copyMakeKey"))}</Link>
              </Button>
            ) : null
          }
        >
          {codedText(intl, st.copyProblem)}
        </Alert>
      ) : null}
      <p className="text-sm">
        {st?.copiedAt
          ? intl.formatMessage(m("stick.copyLast"), {
              when: f.relative(new Date(st.copiedAt)),
              key: st.copyKey ?? "",
            })
          : intl.formatMessage(m("stick.copyNever"))}
      </p>
      {canChange && on && !noKey ? (
        <div className="flex flex-col items-start gap-2">
          <Button variant="outline" busy={busy} onClick={() => void download()}>
            <Download aria-hidden="true" />
            {intl.formatMessage(m("stick.copyDownload"))}
          </Button>
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("stick.copyDownloadHelp"))}
          </p>
        </div>
      ) : null}
    </>
  );
}

function StickSettings() {
  const intl = useIntl();
  const stick = useStick();
  const canChange = usePermission()(stickUpdatePermission);
  const st = stick.data?.status;
  return (
    <div className="mx-auto flex max-w-3xl flex-col gap-6">
      <div className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(messages.usbStickTitle)}</h1>
        <p className="text-muted-foreground">{intl.formatMessage(m("stick.description"))}</p>
      </div>
      {stick.data ? (
        <>
          <Section
            title={intl.formatMessage(m("stick.dataTitle"))}
            description={
              st?.data === "pool" || !canChange
                ? undefined
                : intl.formatMessage(m("stick.dataNone"))
            }
          >
            <Data stick={stick.data} canChange={canChange} />
          </Section>
          <Section title={intl.formatMessage(m("stick.state"))}>
            <State stick={stick.data} />
          </Section>
          {st?.data === "pool" ? (
            <>
              <Section
                title={intl.formatMessage(m("stick.login"))}
                description={intl.formatMessage(m("stick.loginHelp"))}
              >
                <p className="text-sm">
                  {st.admin
                    ? intl.formatMessage(m("stick.loginSet"), { admin: st.admin })
                    : intl.formatMessage(m("stick.loginNone"))}
                </p>
                {canChange ? <LoginForm key={st.admin} admin={st.admin} /> : null}
              </Section>
              <Section
                title={intl.formatMessage(m("stick.copyTitle"))}
                description={intl.formatMessage(m("stick.copyHelp"))}
              >
                <Copies stick={stick.data} canChange={canChange} />
              </Section>
              {canChange ? (
                <Section
                  title={intl.formatMessage(m("stick.spareTitle"))}
                  description={intl.formatMessage(m("stick.spareHelp"))}
                >
                  <SpareStick stick={stick.data} />
                </Section>
              ) : null}
            </>
          ) : null}
        </>
      ) : stick.isPending ? (
        <div className="flex flex-col gap-6" aria-busy="true">
          <Skeleton className="h-64" />
          <Skeleton className="h-32" />
        </div>
      ) : stick.isError ? (
        <ErrorState
          title={intl.formatMessage(m("stick.failed"))}
          error={stick.error}
          onRetry={() => void stick.refetch()}
        />
      ) : (
        <Alert tone="info" title={intl.formatMessage(m("stick.none"))} />
      )}
    </div>
  );
}

/**
 * What a server that runs from a USB stick has besides every other: where
 * its own data is, how its stick is doing, the login of whoever administers
 * it, the copy of the panel's settings on the stick, and a spare stick.
 */
export default function StickSettingsScreen() {
  return (
    <ScreenMessages catalog="stick">
      <StickSettings />
    </ScreenMessages>
  );
}
