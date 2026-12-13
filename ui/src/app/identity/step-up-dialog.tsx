import { ExternalLink, KeyRound } from "lucide-react";
import { type FormEvent, useEffect, useRef, useState } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { Alert } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { ApiError } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { beginStepUpMfa, beginStepUpPasskey, startStepUpRedirect, stepUp } from "./api";
import { ListSkeleton } from "./components";
import { IdentityMessages } from "./i18n";
import { t } from "./messages";
import { page } from "./page";
import { useSession } from "./session";
import type { StepUpReturn } from "./step-up";
import { failureMessage } from "./util";
import { askForPasskey, passkeysSupported } from "./webauthn";

/**
 * A way to confirm it's you: one of the panel's own, or one a provider
 * gives, with the provider's ID after the colon.
 */
type Method =
  | "password"
  | "totp"
  | "passkey"
  | `mfa:${string}`
  | `directory:${string}`
  | `redirect:${string}`;

/** Whether this browser can confirm it's the person with a method the panel offers. */
function usable(method: string): method is Method {
  if (method === "passkey") {
    return passkeysSupported();
  }
  return method === "password" || method === "totp" || /^(mfa|directory|redirect):./.test(method);
}

/** The provider a method of a provider's names. */
function providerOf(method: Method): string {
  return method.slice(method.indexOf(":") + 1);
}

function methodLabel(intl: IntlShape, method: Method, titles: Record<string, string>): string {
  switch (method) {
    case "password":
      return intl.formatMessage(t.stepUpPassword);
    case "totp":
      return intl.formatMessage(t.stepUpCode);
    case "passkey":
      return intl.formatMessage(t.stepUpPasskey);
  }
  return (
    titles[method] ??
    intl.formatMessage(method.startsWith("mfa:") ? t.stepUpAddon : t.stepUpOutside)
  );
}

/** What a second step from an add-on asks once it started. */
interface Prompt {
  ceremony: string;
  text: string;
  input: boolean;
}

function StepUpForm({
  returned,
  onDone,
}: {
  returned?: StepUpReturn | undefined;
  onDone: (ok: boolean) => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const { session, refresh } = useSession();
  const titles = session?.stepUpTitles ?? {};
  const methods = (session?.stepUpMethods ?? []).filter(usable);
  const [method, setMethod] = useState<Method | undefined>(() => {
    // Back from a provider's page with what went wrong, that provider
    // stays chosen, to try again.
    const back = methods.find((m) => returned?.provider && m === `redirect:${returned.provider}`);
    return back ?? methods[0];
  });
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(() => {
    if (!returned?.error) {
      return null;
    }
    // The address says what went wrong by its code only, which a
    // translation says more about when there is one.
    const provider = titles[`redirect:${returned.provider ?? ""}`];
    return new ApiError(400, {
      type: "about:blank",
      status: 400,
      code: returned.error,
      detail: provider
        ? intl.formatMessage(t.stepUpFailedAt, { provider })
        : intl.formatMessage(t.stepUpFailed),
      params: { provider: provider ?? "", reason: "" },
    });
  });
  const [prompt, setPrompt] = useState<Prompt | null>(null);
  // The approval poll reads these as they are when it asks.
  const latest = useRef({ refresh, onDone });
  latest.current = { refresh, onDone };

  const finish = async (run: () => Promise<unknown>) => {
    setBusy(true);
    setError(null);
    try {
      await run();
      await refresh();
      onDone(true);
    } catch (e) {
      setError(e);
      setBusy(false);
    }
  };

  // A second step from an add-on starts as soon as it's chosen: it may
  // send a code, or ask the person to approve elsewhere, which is asked
  // about every few seconds until they did.
  useEffect(() => {
    setPrompt(null);
    if (!method?.startsWith("mfa:")) {
      return;
    }
    let live = true;
    let polling: number | undefined;
    beginStepUpMfa(api, providerOf(method))
      .then((started) => {
        if (!live) {
          return;
        }
        const ceremony = started.ceremony;
        setPrompt({ ceremony, text: started.prompt, input: started.input });
        if (started.input) {
          return;
        }
        polling = window.setInterval(() => {
          stepUp(api, { ceremony })
            .then(async () => {
              window.clearInterval(polling);
              await latest.current.refresh();
              if (live) {
                latest.current.onDone(true);
              }
            })
            .catch((e: unknown) => {
              if (!(e instanceof ApiError && e.code === "auth.pending")) {
                window.clearInterval(polling);
                if (live) {
                  setError(e);
                }
              }
            });
        }, 3000);
      })
      .catch((e: unknown) => {
        if (live) {
          setError(e);
        }
      });
    return () => {
      live = false;
      window.clearInterval(polling);
    };
  }, [api, method]);

  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (!method) {
      return;
    }
    if (method === "password") {
      void finish(() => stepUp(api, { password }));
    } else if (method === "totp") {
      // Authenticator codes are often written in groups, as 123 456.
      void finish(() => stepUp(api, { code: code.replace(/\s/g, "") }));
    } else if (method === "passkey") {
      void finish(async () => {
        const { ceremony, options } = await beginStepUpPasskey(api);
        const credential = await askForPasskey(options);
        await stepUp(api, { ceremony: ceremony ?? "", credential });
      });
    } else if (method.startsWith("directory:")) {
      void finish(() => stepUp(api, { password, provider: providerOf(method) }));
    } else if (method.startsWith("mfa:")) {
      if (prompt) {
        void finish(() => stepUp(api, { ceremony: prompt.ceremony, code: code.trim() }));
      }
    } else {
      // The provider's page sends the browser back to where it is now,
      // which says whether it worked.
      setBusy(true);
      setError(null);
      const back = window.location.pathname + window.location.search;
      startStepUpRedirect(api, providerOf(method), back).then(
        (location) => page.load(location),
        (e: unknown) => {
          setError(e);
          setBusy(false);
        },
      );
    }
  };

  const label = method ? methodLabel(intl, method, titles) : "";
  const waiting = method?.startsWith("mfa:") === true && prompt?.input !== true;

  return (
    <Form onSubmit={submit} className="flex flex-col gap-4">
      <DialogHeader>
        <DialogTitle>{intl.formatMessage(t.stepUpTitle)}</DialogTitle>
        <DialogDescription>
          {intl.formatMessage(session?.impersonation ? t.stepUpImpersonating : t.stepUpDescription)}
        </DialogDescription>
      </DialogHeader>
      {method ? (
        <Tabs
          value={method}
          onValueChange={(v) => {
            setMethod(v as Method);
            setCode("");
            setError(null);
          }}
        >
          {methods.length > 1 ? (
            <TabsList aria-label={intl.formatMessage(t.stepUpHow)}>
              {methods.map((m) => (
                <TabsTrigger key={m} value={m}>
                  {methodLabel(intl, m, titles)}
                </TabsTrigger>
              ))}
            </TabsList>
          ) : null}
          {methods.map((m) => (
            <TabsContent key={m} value={m} className="pt-3">
              {m === "password" || m.startsWith("directory:") ? (
                <Field
                  label={
                    m === "password"
                      ? intl.formatMessage(t.fieldPassword)
                      : intl.formatMessage(t.stepUpDirectoryPassword, { provider: label })
                  }
                >
                  <Input
                    type="password"
                    autoComplete="current-password"
                    value={password}
                    onChange={(e) => setPassword(e.target.value)}
                    autoFocus
                    required
                  />
                </Field>
              ) : null}
              {m === "totp" ? (
                <Field
                  label={intl.formatMessage(t.fieldCode)}
                  description={intl.formatMessage(t.fieldCodeHelp)}
                >
                  <Input
                    inputMode="numeric"
                    autoComplete="one-time-code"
                    value={code}
                    onChange={(e) => setCode(e.target.value)}
                    autoFocus
                    required
                    maxLength={16}
                  />
                </Field>
              ) : null}
              {m === "passkey" ? (
                <p className="text-muted-foreground text-sm">
                  {intl.formatMessage(t.stepUpPasskeyHelp)}
                </p>
              ) : null}
              {m.startsWith("mfa:") ? (
                prompt ? (
                  <div className="flex flex-col gap-3">
                    <p className="text-sm">{prompt.text}</p>
                    {prompt.input ? (
                      <Field label={intl.formatMessage(t.fieldAnswer)}>
                        <Input
                          value={code}
                          onChange={(e) => setCode(e.target.value)}
                          autoComplete="one-time-code"
                          autoFocus
                          required
                          maxLength={64}
                        />
                      </Field>
                    ) : (
                      <p role="status" className="text-muted-foreground text-sm">
                        {intl.formatMessage(t.stepUpWaiting)}
                      </p>
                    )}
                  </div>
                ) : error ? null : (
                  <ListSkeleton rows={1} />
                )
              ) : null}
              {m.startsWith("redirect:") ? (
                <p className="text-muted-foreground text-sm">
                  {intl.formatMessage(t.stepUpRedirectHelp, { provider: label })}
                </p>
              ) : null}
            </TabsContent>
          ))}
        </Tabs>
      ) : (
        <Alert tone="warning">{intl.formatMessage(t.stepUpNone)}</Alert>
      )}
      {error ? <Alert tone="danger">{failureMessage(intl, error)}</Alert> : null}
      <DialogFooter>
        <Button variant="outline" onClick={() => onDone(false)} disabled={busy}>
          {intl.formatMessage(t.cancel)}
        </Button>
        {method && !waiting ? (
          <Button type="submit" busy={busy}>
            {method === "passkey" ? <KeyRound aria-hidden="true" /> : null}
            {method.startsWith("redirect:") ? <ExternalLink aria-hidden="true" /> : null}
            {method === "passkey"
              ? intl.formatMessage(t.stepUpUsePasskey)
              : method.startsWith("redirect:")
                ? intl.formatMessage(t.stepUpContinueAt, { provider: label })
                : intl.formatMessage(t.stepUpConfirm)}
          </Button>
        ) : null}
      </DialogFooter>
    </Form>
  );
}

/**
 * Asks the person to confirm it's them before a sensitive action, the
 * ways they can: never by a password they don't have. Back from a
 * provider's page with what went wrong, it says what.
 */
export default function StepUpDialog({
  returned,
  onDone,
}: {
  returned?: StepUpReturn | undefined;
  onDone: (ok: boolean) => void;
}) {
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onDone(false))}>
      <DialogContent>
        <IdentityMessages>
          <StepUpForm returned={returned} onDone={onDone} />
        </IdentityMessages>
      </DialogContent>
    </Dialog>
  );
}
