import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { toast } from "@/design/components/ui/toaster";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import { usePermission } from "../modules";
import { ScreenMessages } from "../screens/catalog";
import { ChangeDialog, type ChangeFlow, useChangeFlow } from "../settings/change-flow";
import { type Stick, type StickStatus, stickKey, stickUpdatePermission, useStick } from "./api";
import { m } from "./messages";
import { type Restart, Waiting } from "./waiting";

/** The day an image's Debian system was built, which its version ends with, such as 1.2.3+20261215. */
function builtOn(intl: IntlShape, image: string): string {
  const day = /\+(\d{4})(\d{2})(\d{2})$/.exec(image);
  return day
    ? intl.formatDate(Date.UTC(Number(day[1]), Number(day[2]) - 1, Number(day[3])), {
        dateStyle: "medium",
        timeZone: "UTC",
      })
    : "";
}

/** The version of Racksail an image has. */
const racksailOf = (image: string | undefined) => image?.split("+")[0] ?? "";

/** What each action on the server's images asks for, as its preview. */
function useImageActions(stick: Stick, flow: ChangeFlow) {
  const api = useApi();
  const params = (dryRun: boolean) => ({ params: { path: { id: stick.id }, query: { dryRun } } });
  const path = "/api/v1/core/usb-stick/{id}/actions";
  return {
    install: (keepRacksail: boolean) =>
      void flow.preview((dryRun) =>
        unwrap(
          api.POST(`${path}/install_image`, {
            ...params(dryRun),
            body: { version: stick.status?.available?.version, keepRacksail },
          }),
        ),
      ),
    keep: () =>
      void flow.preview((dryRun) => unwrap(api.POST(`${path}/keep_image`, params(dryRun)))),
    restart: () =>
      void flow.preview((dryRun) => unwrap(api.POST(`${path}/restart`, params(dryRun)))),
    goBack: () =>
      void flow.preview((dryRun) => unwrap(api.POST(`${path}/go_back`, params(dryRun)))),
  };
}

/** The image there is to get: what it brings, how much there is to download, and the ways to take it. */
function Available({
  status,
  canInstall,
  busy,
  onInstall,
}: {
  status: StickStatus;
  canInstall: boolean;
  busy: boolean;
  onInstall: (keepRacksail: boolean) => void;
}) {
  const intl = useIntl();
  const f = useFormat();
  const image = status.available;
  if (!image) {
    return null;
  }
  const newRacksail = image.racksail !== racksailOf(status.image);
  return (
    <Alert
      tone="info"
      title={intl.formatMessage(m("stick.imagesAvailable"), { image: image.version })}
      actions={
        canInstall ? (
          <>
            <Button
              size="sm"
              disabled={busy}
              aria-haspopup="dialog"
              onClick={() => onInstall(false)}
            >
              {intl.formatMessage(m("stick.imagesInstall"))}
            </Button>
            {newRacksail ? (
              <Button
                size="sm"
                variant="outline"
                disabled={busy}
                aria-haspopup="dialog"
                onClick={() => onInstall(true)}
              >
                {intl.formatMessage(m("stick.imagesInstallDebian"))}
              </Button>
            ) : null}
          </>
        ) : null
      }
    >
      <p>
        {intl.formatMessage(m("stick.imagesBuilt"), {
          built: builtOn(intl, image.version),
          size: f.bytes(image.downloadBytes),
        })}
      </p>
      {newRacksail ? (
        <p>{intl.formatMessage(m("stick.imagesRacksail"), { version: image.racksail })}</p>
      ) : null}
      {image.compilesZfs ? <p>{intl.formatMessage(m("stick.imagesZfs"))}</p> : null}
      {image.notesUrl ? (
        <a
          className="text-primary underline-offset-4 hover:underline"
          href={image.notesUrl}
          target="_blank"
          rel="noreferrer"
        >
          {intl.formatMessage(m("stick.imagesNotes"))}
        </a>
      ) : null}
    </Alert>
  );
}

function ImageCard({ stick }: { stick: Stick }) {
  const intl = useIntl();
  const api = useApi();
  const f = useFormat();
  const queryClient = useQueryClient();
  const allowed = usePermission();
  const [checking, setChecking] = useState(false);
  const [restart, setRestart] = useState<Restart | null>(null);
  const flow = useChangeFlow();
  const restarts = useChangeFlow({
    restarts: true,
    onApplied: (applied) => setRestart({ for: "restart", job: applied?.job || undefined }),
  });
  const actions = useImageActions(stick, flow);
  const restarting = useImageActions(stick, restarts);
  const st = stick.status;
  if (!st) {
    return null;
  }
  const busy = flow.busy || restarts.busy;
  const canChange = allowed(stickUpdatePermission) && st.data === "pool" && st.present;
  const check = async () => {
    setChecking(true);
    try {
      await unwrap(
        api.POST("/api/v1/core/usb-stick/{id}/actions/check_image", {
          params: { path: { id: stick.id } },
        }),
      );
      await queryClient.invalidateQueries({ queryKey: stickKey });
    } catch (error) {
      toast.error(errorMessage(intl, error));
    } finally {
      setChecking(false);
    }
  };
  return (
    <Card aria-labelledby="stick-image">
      <CardHeader>
        <CardTitle id="stick-image">{intl.formatMessage(m("stick.images"))}</CardTitle>
        <CardDescription>
          {intl.formatMessage(m("stick.imagesRunning"), {
            image: st.image ?? "",
            built: builtOn(intl, st.image ?? ""),
          })}
        </CardDescription>
      </CardHeader>
      {restart ? (
        <CardContent>
          <Waiting restart={restart} to="/settings/updates" onAgain={() => setRestart(null)} />
        </CardContent>
      ) : (
        <>
          <CardContent className="flex flex-col gap-3">
            <p className="text-sm">{intl.formatMessage(m("stick.imagesHelp"))}</p>
            {st.data === "memory" ? (
              <Alert tone="info">{intl.formatMessage(m("stick.imagesNotKept"))}</Alert>
            ) : st.present ? null : (
              <Alert tone="warning" title={intl.formatMessage(m("stick.away"))}>
                {intl.formatMessage(m("stick.awayHelp"))}
              </Alert>
            )}
            {st.trial ? (
              <Alert
                tone="info"
                title={intl.formatMessage(m("stick.imagesTrial"), { image: st.image ?? "" })}
              >
                {intl.formatMessage(m("stick.imagesTrialHelp"), { previous: st.previous ?? "" })}
              </Alert>
            ) : null}
            {st.chosen ? (
              <Alert
                tone="warning"
                title={intl.formatMessage(m("stick.imagesPicked"))}
                actions={
                  canChange ? (
                    <Button size="sm" disabled={busy} aria-haspopup="dialog" onClick={actions.keep}>
                      {intl.formatMessage(m("stick.imagesKeep"))}
                    </Button>
                  ) : null
                }
              >
                {intl.formatMessage(m("stick.imagesPickedHelp"), { previous: st.previous ?? "" })}
              </Alert>
            ) : null}
            {st.wentBack && !st.wentBack.byHand ? (
              <Alert
                tone="warning"
                title={intl.formatMessage(m("stick.imagesWentBack"), { image: st.wentBack.image })}
              >
                {st.wentBack.reason}
              </Alert>
            ) : null}
            {st.next ? (
              <Alert
                tone="success"
                title={intl.formatMessage(m("stick.imagesNext"), { image: st.next })}
                actions={
                  canChange ? (
                    <Button
                      size="sm"
                      disabled={busy}
                      aria-haspopup="dialog"
                      onClick={restarting.restart}
                    >
                      {intl.formatMessage(m("stick.imagesRestart"))}
                    </Button>
                  ) : null
                }
              >
                {intl.formatMessage(m("stick.imagesNextHelp"))}
              </Alert>
            ) : null}
            <Available
              status={st}
              canInstall={canChange && !st.trial}
              busy={busy}
              onInstall={actions.install}
            />
            {!st.available && !st.next && st.checkedAt ? (
              <p className="text-sm">
                {intl.formatMessage(m("stick.imagesUpToDate"), {
                  when: f.relative(new Date(st.checkedAt)),
                })}
              </p>
            ) : null}
            {st.checkError ? (
              <Alert tone="warning" title={intl.formatMessage(m("stick.imagesCheckFailed"))}>
                {st.checkError}
              </Alert>
            ) : null}
          </CardContent>
          {canChange ? (
            <CardFooter className="flex flex-wrap gap-2">
              <Button variant="outline" busy={checking} onClick={() => void check()}>
                {intl.formatMessage(m("stick.imagesCheck"))}
              </Button>
              {st.previous ? (
                <Button
                  variant="destructive"
                  disabled={busy}
                  aria-haspopup="dialog"
                  onClick={restarting.goBack}
                >
                  {intl.formatMessage(m("stick.imagesGoBack"), { previous: st.previous })}
                </Button>
              ) : null}
            </CardFooter>
          ) : null}
        </>
      )}
      <ChangeDialog flow={flow} />
      <ChangeDialog flow={restarts} />
    </Card>
  );
}

function Images() {
  const intl = useIntl();
  const stick = useStick();
  if (stick.data) {
    return <ImageCard stick={stick.data} />;
  }
  if (stick.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("stick.failed"))}
        error={stick.error}
        onRetry={() => void stick.refetch()}
      />
    );
  }
  return stick.isPending ? <Skeleton className="h-40" aria-busy="true" /> : null;
}

/**
 * The system image a server that runs from a USB stick has, newer ones and
 * the one before, in place of what installed servers have for Debian's
 * next release.
 */
export default function StickImages() {
  return (
    <ScreenMessages catalog="stick" fallback={<Skeleton className="h-40" />}>
      <Images />
    </ScreenMessages>
  );
}
