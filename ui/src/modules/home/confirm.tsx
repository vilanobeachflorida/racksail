import { ShieldCheck } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { useStepUp } from "@/app/identity/step-up";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { EmptyState } from "@/design/components/ui/states";
import { HomeMessages } from "./catalog";
import { m } from "./m";

/**
 * Where an app's sign-in goes on: the panel's OpenID Connect provider,
 * which sends the browser back to the app once the person confirmed it's
 * them, or with cancel, tells the app they didn't. Nothing else is ever a
 * place to go on to, so a link can't send people anywhere.
 */
export function signInStep(id: string, cancel = false): string {
  const query = new URLSearchParams({ id });
  if (cancel) {
    query.set("cancel", "1");
  }
  return `/api/v1/home/oidc/login?${query.toString()}`;
}

/** The sign-in the provider sent the browser here for. */
function signInId(): string {
  return new URLSearchParams(window.location.search).get("id") ?? "";
}

/**
 * An app asked that the person have proved who they are lately, as some
 * do before a sensitive step, and they signed in to the panel longer ago:
 * they confirm it's them, with their password, an authenticator code or a
 * passkey, and go back to the app; or go back without, which the app
 * hears. confirm asks them, and go leaves the panel for the provider.
 */
export function Confirm({
  confirm,
  go,
}: {
  confirm: () => Promise<boolean>;
  go: (to: string) => void;
}) {
  const intl = useIntl();
  const [id] = useState(signInId);
  const [asking, setAsking] = useState(false);
  if (id === "") {
    return (
      <EmptyState
        title={intl.formatMessage(m("home.confirm.title"))}
        description={intl.formatMessage(m("home.confirm.none"))}
      />
    );
  }
  const goOn = async () => {
    setAsking(true);
    if (await confirm()) {
      go(signInStep(id));
      return;
    }
    setAsking(false);
  };
  return (
    <Card className="mx-auto w-full max-w-lg" aria-labelledby="home-confirm-title">
      <CardHeader>
        <CardTitle id="home-confirm-title" className="flex items-center gap-2">
          <ShieldCheck className="size-4" aria-hidden="true" />
          {intl.formatMessage(m("home.confirm.title"))}
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <p className="text-sm">{intl.formatMessage(m("home.confirm.lead"))}</p>
        <div className="flex flex-wrap gap-2">
          <Button onClick={() => void goOn()} disabled={asking}>
            {intl.formatMessage(m("home.confirm.goOn"))}
          </Button>
          <Button variant="ghost" onClick={() => go(signInStep(id, true))}>
            {intl.formatMessage(m("home.confirm.back"))}
          </Button>
        </div>
      </CardContent>
    </Card>
  );
}

export default function ConfirmScreen() {
  const { confirm } = useStepUp();
  return (
    <HomeMessages>
      <Confirm confirm={confirm} go={(to) => window.location.assign(to)} />
    </HomeMessages>
  );
}
