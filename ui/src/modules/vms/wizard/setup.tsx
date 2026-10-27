import { useQuery } from "@tanstack/react-query";
import { KeyRound } from "lucide-react";
import { useState } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { useViewing } from "@/app/identity/session";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Field } from "@/design/components/ui/field";
import { Input, Textarea } from "@/design/components/ui/input";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { list } from "../api";
import { m } from "../m";
import type { Draft } from "../screens/new";
import { lines, packagePattern, sshKeyPattern, userPattern, words } from "../wizard";

/** What a machine's cloud-init asks for, as the step's fields hold it. */
interface Fields {
  user: string;
  keys: string;
  packages: string;
  timezone: string;
  userData: string;
}

/** The time zone the browser is in, which a new machine takes unless told otherwise. */
function browserZone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  } catch {
    return "UTC";
  }
}

/** What is wrong with cloud-init's settings, by field, before the panel is asked. */
export function setupProblems(intl: IntlShape, f: Fields): Partial<Record<keyof Fields, string>> {
  const out: Partial<Record<keyof Fields, string>> = {};
  if (f.user.trim() && !userPattern.test(f.user.trim())) {
    out.user = intl.formatMessage(m("vms.setup.userBad"));
  }
  if (lines(f.keys).some((k) => !sshKeyPattern.test(k))) {
    out.keys = intl.formatMessage(m("vms.setup.keysBad"));
  }
  if (words(f.packages).some((p) => !packagePattern.test(p))) {
    out.packages = intl.formatMessage(m("vms.setup.packagesBad"));
  }
  if (
    f.timezone.trim() &&
    !/^(UTC|[A-Z][A-Za-z_-]+(\/[A-Za-z0-9_+-]+){1,2})$/.test(f.timezone.trim())
  ) {
    out.timezone = intl.formatMessage(m("vms.setup.timezoneBad"));
  }
  return out;
}

/**
 * The third step of a machine made from a cloud image: what cloud-init
 * sets up on its first boot, the user with SSH keys, packages, the time
 * zone and any more cloud-config.
 */
export function SetupStep({
  draft,
  onChange,
  onBack,
  onNext,
}: {
  draft: Draft;
  onChange: (draft: Draft) => void;
  onBack: (() => void) | undefined;
  onNext: () => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const viewing = useViewing();
  const c = draft.spec.cloudInit ?? {};
  const [fields, setFields] = useState<Fields>(() => ({
    user: c.user ?? "",
    keys: list(c.sshKeys).join("\n"),
    packages: list(c.packages).join(" "),
    timezone: c.timezone ?? browserZone(),
    userData: c.userData ?? "",
  }));
  const [tried, setTried] = useState(false);
  // The person's own keys, which they may add with one press.
  const mine = useQuery({
    queryKey: ["me", "ssh-keys"],
    queryFn: async () => list((await unwrap(api.GET("/api/v1/me/ssh-keys"))).keys),
    enabled: !viewing,
    retry: false,
  });
  const problems = tried ? setupProblems(intl, fields) : {};
  const container = draft.spec.type === "container";
  const own = list(mine.data);
  const typed = new Set(lines(fields.keys));
  const missing = own.filter((k) => !typed.has(k.publicKey));
  // What was typed goes into the draft whichever way the person leaves.
  const save = () => {
    const user = fields.user.trim();
    const keys = lines(fields.keys);
    const packages = words(fields.packages);
    const timezone = fields.timezone.trim();
    const userData = fields.userData.trim();
    onChange({
      ...draft,
      spec: {
        ...draft.spec,
        cloudInit: {
          ...(user ? { user } : {}),
          ...(keys.length > 0 ? { sshKeys: keys } : {}),
          ...(packages.length > 0 ? { packages } : {}),
          ...(timezone && timezone !== "UTC" ? { timezone } : {}),
          ...(userData ? { userData } : {}),
        },
      },
    });
  };
  const next = () => {
    setTried(true);
    if (Object.keys(setupProblems(intl, fields)).length > 0) {
      return;
    }
    save();
    onNext();
  };
  return (
    <div className="flex flex-col gap-6">
      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m("vms.setup.title"))}</CardTitle>
          <CardDescription>
            {intl.formatMessage(container ? m("vms.setup.helpContainer") : m("vms.setup.help"))}
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <div className="grid gap-4 md:grid-cols-2">
            <Field
              label={intl.formatMessage(m("vms.setup.user"))}
              description={intl.formatMessage(m("vms.setup.userHelp"))}
              error={problems.user}
            >
              <Input
                value={fields.user}
                spellCheck={false}
                autoComplete="off"
                onChange={(e) => setFields({ ...fields, user: e.target.value })}
              />
            </Field>
            <Field
              label={intl.formatMessage(m("vms.setup.timezone"))}
              description={intl.formatMessage(m("vms.setup.timezoneHelp"))}
              error={problems.timezone}
            >
              <Input
                value={fields.timezone}
                spellCheck={false}
                onChange={(e) => setFields({ ...fields, timezone: e.target.value })}
              />
            </Field>
          </div>
          <Field
            label={intl.formatMessage(m("vms.setup.keys"))}
            description={intl.formatMessage(m("vms.setup.keysHelp"))}
            error={problems.keys}
          >
            <Textarea
              value={fields.keys}
              rows={4}
              spellCheck={false}
              className="font-mono text-xs"
              onChange={(e) => setFields({ ...fields, keys: e.target.value })}
            />
          </Field>
          {missing.length > 0 ? (
            <Button
              variant="outline"
              size="sm"
              className="self-start"
              onClick={() =>
                setFields({
                  ...fields,
                  keys: [...lines(fields.keys), ...missing.map((k) => k.publicKey)].join("\n"),
                })
              }
            >
              <KeyRound aria-hidden="true" />
              {intl.formatMessage(m("vms.setup.addMine"), { count: missing.length })}
            </Button>
          ) : null}
          <Field
            label={intl.formatMessage(m("vms.setup.packages"))}
            description={intl.formatMessage(m("vms.setup.packagesHelp"))}
            error={problems.packages}
          >
            <Input
              value={fields.packages}
              spellCheck={false}
              onChange={(e) => setFields({ ...fields, packages: e.target.value })}
            />
          </Field>
          <Field
            label={intl.formatMessage(m("vms.setup.userData"))}
            description={intl.formatMessage(m("vms.setup.userDataHelp"))}
          >
            <Textarea
              value={fields.userData}
              rows={6}
              spellCheck={false}
              className="font-mono text-xs"
              onChange={(e) => setFields({ ...fields, userData: e.target.value })}
            />
          </Field>
        </CardContent>
      </Card>
      <div className="flex justify-between gap-2">
        {onBack ? (
          <Button
            variant="outline"
            onClick={() => {
              save();
              onBack();
            }}
          >
            {intl.formatMessage(m("vms.wizard.back"))}
          </Button>
        ) : (
          <span />
        )}
        <Button onClick={next}>{intl.formatMessage(m("vms.wizard.next"))}</Button>
      </div>
    </div>
  );
}
