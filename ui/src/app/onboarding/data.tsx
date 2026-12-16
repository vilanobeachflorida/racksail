import { useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { usePermission } from "../modules";
import { ScreenMessages } from "../screens/catalog";
import { stickUpdatePermission, useStick } from "../stick/api";
import { FirstData } from "../stick/data";
import { m as stick } from "../stick/messages";
import { stateOf, wizardKey } from "./api";
import { onboardingMessages as m } from "./messages";
import type { StepProps } from "./step";

function DataStep({ wizard, onDone }: StepProps) {
  const intl = useIntl();
  const queryClient = useQueryClient();
  const loaded = useStick();
  const canChange = usePermission()(stickUpdatePermission);
  const kept = loaded.data?.status?.data === "pool";
  const marked = stateOf(wizard, "data") === "done";
  // The panel marks the step itself once the data has a place, which may
  // have happened on the settings page.
  useEffect(() => {
    if (kept && !marked) {
      void queryClient.invalidateQueries({ queryKey: wizardKey });
    }
  }, [kept, marked, queryClient]);
  if (loaded.isPending) {
    return <Skeleton className="h-48 w-full" />;
  }
  if (loaded.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(stick("stick.failed"))}
        error={loaded.error}
        onRetry={() => void loaded.refetch()}
      />
    );
  }
  if (!loaded.data) {
    return <Alert tone="info">{intl.formatMessage(stick("stick.none"))}</Alert>;
  }
  if (kept) {
    return (
      <div className="flex flex-col items-start gap-4">
        <Alert tone="success">
          {intl.formatMessage(stick("stick.dataKept"), { pool: loaded.data.status?.pool ?? "" })}
        </Alert>
        <Button onClick={onDone}>{intl.formatMessage(m.continue)}</Button>
      </div>
    );
  }
  return canChange ? (
    <FirstData stick={loaded.data} to="/welcome" />
  ) : (
    <Alert tone="info">{intl.formatMessage(stick("stick.dataNone"))}</Alert>
  );
}

/**
 * The wizard's first step on a server that runs from a USB stick: where its
 * own data goes, or which server it was before.
 */
export default function Data(props: StepProps) {
  return (
    <ScreenMessages catalog="stick" fallback={<Skeleton className="h-48 w-full" />}>
      <DataStep {...props} />
    </ScreenMessages>
  );
}
