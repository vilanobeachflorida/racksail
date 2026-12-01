import { ShieldCheck } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { useStepUp } from "@/app/identity/step-up";
import { Button } from "@/design/components/ui/button";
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
  // The screen's title says what it's for in both cases: confirming, or
  // finding there's nothing to confirm.
  const title = (
    <h1 className="flex items-center gap-2 font-semibold text-2xl">
      <ShieldCheck className="size-6 shrink-0" aria-hidden="true" />
      {intl.formatMessage(m("home.confirm.title"))}
    </h1>
  );
  if (id === "") {
    return (
      <div className="mx-auto flex w-full max-w-lg flex-col gap-2">
        {title}
        <p className="text-muted-foreground">{intl.formatMessage(m("home.confirm.none"))}</p>
      </div>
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
    <div className="mx-auto flex w-full max-w-lg flex-col gap-6">
      <header className="flex flex-col gap-2">
        {title}
        <p className="text-muted-foreground">{intl.formatMessage(m("home.confirm.lead"))}</p>
      </header>
      <div className="flex flex-wrap gap-2">
        <Button onClick={() => void goOn()} disabled={asking}>
          {intl.formatMessage(m("home.confirm.goOn"))}
        </Button>
        <Button variant="ghost" onClick={() => go(signInStep(id, true))}>
          {intl.formatMessage(m("home.confirm.back"))}
        </Button>
      </div>
    </div>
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
