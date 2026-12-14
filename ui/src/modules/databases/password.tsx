import { KeyRound } from "lucide-react";
import { useId, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import type { ResourceContext } from "@/modules/types";
import { ownerLabel, rotatePassword, userOf } from "./api";
import { DatabasesMessages } from "./catalog";
import { m, useChange } from "./parts";

/** The shortest password the panel takes for a database user. */
const minLength = 12;

/**
 * A user's password: when it last changed, and changing it, to one the
 * panel makes or one typed here, through the change preview.
 */
function Password({ resource }: ResourceContext) {
  const intl = useIntl();
  const api = useApi();
  const format = useFormat();
  const allowed = usePermission();
  const change = useChange();
  const { spec, status } = userOf(resource);
  const owned = Boolean(resource.labels?.[ownerLabel]);
  // A password the panel makes reaches the configuration of the site or app
  // the user was made for, and is never shown; for a user of the person's
  // own, the password they type is the one they can give their apps.
  const [mode, setMode] = useState<"generate" | "type">(owned ? "generate" : "type");
  const [password, setPassword] = useState("");
  const generateId = useId();
  const typeId = useId();
  const tooShort = mode === "type" && password.length < minLength;
  return (
    <div className="flex max-w-xl flex-col gap-4">
      <p className="text-sm">
        {status.rotatedAt
          ? intl.formatMessage(m("databases.password.changed"), {
              when: format.relative(new Date(status.rotatedAt)),
            })
          : intl.formatMessage(m("databases.password.neverChanged"))}
      </p>
      {status.hosts?.length ? (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("databases.password.hosts"), {
            hosts: intl.formatList(status.hosts, { type: "conjunction" }),
          })}
        </p>
      ) : null}
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(
          owned ? m("databases.password.ownedHelp") : m("databases.password.appsHelp"),
        )}
      </p>
      {allowed("databases.user.update") ? (
        <Form
          className="flex flex-col gap-3"
          onSubmit={(event) => {
            event.preventDefault();
            if (tooShort) {
              return;
            }
            const typed = mode === "type" ? password : undefined;
            change.start(
              intl.formatMessage(m("databases.password.change"), { user: spec.username }),
              intl.formatMessage(m("databases.password.changeHelp")),
              {
                send: (options) => rotatePassword(api, resource.id, typed, options),
                // The new password goes with the change, which previews don't keep.
                carriesSecrets: true,
              },
            );
          }}
        >
          <RadioGroup
            value={mode}
            onValueChange={(v) => setMode(v === "type" ? "type" : "generate")}
            aria-label={intl.formatMessage(m("databases.password.how"))}
          >
            <div className="flex items-center gap-2">
              <RadioGroupItem value="generate" id={generateId} />
              <Label htmlFor={generateId}>
                {intl.formatMessage(m("databases.password.generate"))}
              </Label>
            </div>
            <div className="flex items-center gap-2">
              <RadioGroupItem value="type" id={typeId} />
              <Label htmlFor={typeId}>{intl.formatMessage(m("databases.password.type"))}</Label>
            </div>
          </RadioGroup>
          {mode === "type" ? (
            <Field
              label={intl.formatMessage(m("databases.password.new"))}
              description={intl.formatMessage(m("databases.password.length"), { min: minLength })}
              {...(password !== "" && tooShort
                ? {
                    error: intl.formatMessage(m("databases.password.tooShort"), { min: minLength }),
                  }
                : {})}
              check={
                tooShort
                  ? intl.formatMessage(m("databases.password.tooShort"), { min: minLength })
                  : undefined
              }
            >
              {(control) => (
                <Input
                  {...control}
                  type="password"
                  autoComplete="new-password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                />
              )}
            </Field>
          ) : null}
          <Button type="submit" className="self-start">
            <KeyRound aria-hidden="true" />
            {intl.formatMessage(m("databases.password.submit"))}
          </Button>
        </Form>
      ) : null}
      {change.dialog}
    </div>
  );
}

export default function PasswordTab(props: ResourceContext) {
  return (
    <DatabasesMessages>
      <Password {...props} />
    </DatabasesMessages>
  );
}
