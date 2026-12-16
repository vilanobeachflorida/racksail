import { useQueryClient } from "@tanstack/react-query";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input, Textarea } from "@/design/components/ui/input";
import { toast } from "@/design/components/ui/toaster";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useStepUp } from "../identity/step-up";
import { stickKey } from "./api";
import { m } from "./messages";

/** The login of whoever administers the server over SSH and at its screen, as the form has it. */
export interface LoginDraft {
  username: string;
  password: string;
  keys: string;
}

export const emptyLogin: LoginDraft = { username: "", password: "", keys: "" };

const keysOf = (draft: LoginDraft) =>
  draft.keys
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "");

/** Whether a login was filled in at all, in part or whole. */
export function loginGiven(draft: LoginDraft): boolean {
  return draft.username.trim() !== "" || draft.password !== "" || keysOf(draft).length > 0;
}

/** Saves the login on the server and its stick; whoever asks confirms it's them first. */
export function useSaveLogin(): (draft: LoginDraft) => Promise<void> {
  const api = useApi();
  const queryClient = useQueryClient();
  const { guard } = useStepUp();
  return async (draft) => {
    await guard(() =>
      unwrap(
        api.PUT("/api/v1/core/usb-stick/login", {
          body: {
            username: draft.username.trim(),
            ...(draft.password !== "" ? { password: draft.password } : {}),
            ...(keysOf(draft).length > 0 ? { sshKeys: keysOf(draft) } : {}),
          },
        }),
      ),
    );
    await queryClient.invalidateQueries({ queryKey: stickKey });
  };
}

/** The fields of the login. With none of them filled in, there is nothing to check. */
export function LoginFields({
  draft,
  onChange,
}: {
  draft: LoginDraft;
  onChange: (draft: LoginDraft) => void;
}) {
  const intl = useIntl();
  const given = loginGiven(draft);
  return (
    <>
      <Field
        label={intl.formatMessage(m("stick.loginName"))}
        description={intl.formatMessage(m("stick.loginNameHelp"))}
      >
        <Input
          value={draft.username}
          required={given}
          pattern="[a-z][a-z0-9_\-]{0,31}"
          autoComplete="off"
          autoCapitalize="none"
          spellCheck={false}
          translate="no"
          onChange={(e) => onChange({ ...draft, username: e.target.value })}
        />
      </Field>
      <Field
        label={intl.formatMessage(m("stick.loginPassword"))}
        description={intl.formatMessage(m("stick.loginPasswordHelp"))}
        check={
          given && draft.password === "" && keysOf(draft).length === 0
            ? intl.formatMessage(m("stick.loginMissing"))
            : undefined
        }
      >
        <Input
          type="password"
          value={draft.password}
          maxLength={128}
          autoComplete="new-password"
          onChange={(e) => onChange({ ...draft, password: e.target.value })}
        />
      </Field>
      <Field
        label={intl.formatMessage(m("stick.loginKeys"))}
        description={intl.formatMessage(m("stick.loginKeysHelp"))}
      >
        <Textarea
          value={draft.keys}
          rows={3}
          spellCheck={false}
          translate="no"
          className="font-mono"
          onChange={(e) => onChange({ ...draft, keys: e.target.value })}
        />
      </Field>
    </>
  );
}

/** Gives the server another login, or the first. */
export function LoginForm({ admin }: { admin: string | undefined }) {
  const intl = useIntl();
  const save = useSaveLogin();
  const start = { ...emptyLogin, username: admin ?? "" };
  const [draft, setDraft] = useState<LoginDraft>(start);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setProblem(null);
    try {
      await save(draft);
      toast.success(intl.formatMessage(m("stick.loginSaved"), { admin: draft.username.trim() }));
      setDraft({ ...emptyLogin, username: draft.username.trim() });
    } catch (error) {
      setProblem(errorMessage(intl, error));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Form className="flex flex-col gap-4" onSubmit={(e) => void submit(e)}>
      <LoginFields draft={draft} onChange={setDraft} />
      {problem ? (
        <Alert tone="danger" title={intl.formatMessage(m("stick.loginFailed"))}>
          {problem}
        </Alert>
      ) : null}
      <div>
        <Button type="submit" variant="outline" busy={busy} disabled={!loginGiven(draft)}>
          {intl.formatMessage(m("stick.loginSave"))}
        </Button>
      </div>
    </Form>
  );
}
