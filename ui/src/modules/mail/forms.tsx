import { useQuery } from "@tanstack/react-query";
import { Eye, EyeOff, Plus, RefreshCw, Trash2 } from "lucide-react";
import { type ReactNode, useId, useState } from "react";
import { useIntl } from "react-intl";
import { isForbidden } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { Field, Label } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { ErrorState } from "@/design/components/ui/states";
import { words as designWords, useDesignIntl } from "@/design/words";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { t } from "./messages";

type Account = Schemas["CoreAccount"];

/** The accounts the person can see, which mail domains belong to. */
export function useAccounts() {
  const api = useApi();
  return useQuery({
    queryKey: ["resources", "core.account", "mail-owners"],
    queryFn: async (): Promise<Account[]> => {
      const page = await unwrap(
        api.GET("/api/v1/core/accounts", { params: { query: { limit: 1000 } } }),
      );
      return page.items ?? [];
    },
  });
}

/** Who a new domain belongs to, chosen among the accounts the person can see. */
export function AccountField({
  value,
  onChange,
  error,
}: {
  value: string;
  onChange: (id: string) => void;
  error?: string | undefined;
}) {
  const intl = useDesignIntl();
  const accounts = useAccounts();
  const list = accounts.data ?? [];
  // Someone who may not list the accounts has none to choose from, which is no failure.
  if (accounts.isError && !isForbidden(accounts.error)) {
    return (
      <ErrorState
        title={intl.formatMessage(t("mail.form.accountsFailed"))}
        error={accounts.error}
        onRetry={() => void accounts.refetch()}
      />
    );
  }
  return (
    <Field
      label={intl.formatMessage(t("mail.form.account"))}
      description={intl.formatMessage(t("mail.form.accountHelp"))}
      error={error}
      check={value ? undefined : intl.formatMessage(t("mail.form.accountMissing"))}
      required
      requiredLabel={intl.formatMessage(designWords.formRequiredMark)}
      className="max-w-md"
    >
      {(control) => (
        <Select value={value} onValueChange={onChange} disabled={accounts.isPending}>
          <SelectTrigger {...control}>
            <SelectValue placeholder={intl.formatMessage(t("mail.form.chooseAccount"))} />
          </SelectTrigger>
          <SelectContent>
            {list.map((a) => (
              <SelectItem key={a.id} value={a.id}>
                {a.spec.name ? `${a.spec.name} (${a.spec.slug})` : a.spec.slug}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      )}
    </Field>
  );
}

/** A text field of a form, with its help and the panel's problem with it. */
export function TextField({
  label,
  description,
  value,
  onChange,
  error,
  required,
  placeholder,
  type,
  inputMode,
  className,
  autoComplete,
  mono,
}: {
  label: string;
  description?: string;
  value: string;
  onChange: (value: string) => void;
  error?: string | undefined;
  required?: boolean;
  placeholder?: string;
  type?: string;
  inputMode?: "text" | "email" | "numeric" | "url";
  className?: string;
  autoComplete?: string;
  mono?: boolean;
}) {
  const intl = useDesignIntl();
  return (
    <Field
      label={label}
      description={description}
      error={error}
      required={required}
      requiredLabel={intl.formatMessage(designWords.formRequiredMark)}
      {...(className ? { className } : {})}
    >
      <Input
        value={value}
        onChange={(e) => onChange(e.target.value)}
        spellCheck={false}
        {...(type ? { type } : {})}
        {...(inputMode ? { inputMode } : {})}
        {...(placeholder ? { placeholder } : {})}
        {...(autoComplete ? { autoComplete } : {})}
        {...(mono ? { className: "font-mono" } : {})}
        required={required}
      />
    </Field>
  );
}

/** One of a few choices, each with what it means. */
export function ChoiceField<V extends string>({
  label,
  value,
  onChange,
  options,
  name,
}: {
  label: string;
  value: V;
  onChange: (value: V) => void;
  options: readonly { value: V; label: string; description?: string }[];
  name: string;
}) {
  return (
    <fieldset className="flex flex-col gap-2">
      <legend className="mb-1 font-medium text-sm">{label}</legend>
      <RadioGroup value={value} onValueChange={(v) => onChange(v as V)} name={name}>
        {options.map((o) => {
          const id = `${name}-${o.value}`;
          return (
            <div key={o.value} className="flex items-start gap-2">
              <RadioGroupItem id={id} value={o.value} className="mt-0.5" />
              <div className="flex flex-col gap-0.5">
                <Label htmlFor={id}>{o.label}</Label>
                {o.description ? (
                  <p className="text-muted-foreground text-xs">{o.description}</p>
                ) : null}
              </div>
            </div>
          );
        })}
      </RadioGroup>
    </fieldset>
  );
}

/** A list of addresses, or other short lines, to add to and remove from. */
export function ListField({
  label,
  description,
  values,
  onChange,
  error,
  placeholder,
  addLabel,
  itemLabel,
  max = 100,
}: {
  label: string;
  description?: string;
  values: readonly string[];
  onChange: (values: string[]) => void;
  error?: string | undefined;
  placeholder?: string;
  addLabel: string;
  /** Names the nth line for screen readers. */
  itemLabel: (n: number) => string;
  max?: number;
}) {
  const intl = useIntl();
  const errorId = useId();
  const rows = values.length === 0 ? [""] : values;
  return (
    <fieldset className="flex flex-col gap-2">
      <legend className="mb-1 font-medium text-sm">{label}</legend>
      {description ? <p className="text-muted-foreground text-xs">{description}</p> : null}
      {rows.map((v, i) => (
        // Lines are edited in place, so their position is what tells them apart.
        // biome-ignore lint/suspicious/noArrayIndexKey: the rows are positions in the list
        <div key={i} className="flex items-center gap-2">
          <Input
            value={v}
            aria-label={itemLabel(i + 1)}
            // The first line stands for the list, so a form counts its
            // problem once and takes focus there.
            {...(error && i === 0
              ? { "aria-invalid": true as const, "aria-describedby": errorId }
              : {})}
            spellCheck={false}
            {...(placeholder ? { placeholder } : {})}
            onChange={(e) => onChange(rows.map((x, j) => (j === i ? e.target.value : x)))}
          />
          <Button
            type="button"
            variant="ghost"
            size="icon"
            aria-label={intl.formatMessage(t("mail.form.removeLine"), { n: i + 1 })}
            onClick={() => onChange(rows.filter((_, j) => j !== i))}
          >
            <Trash2 aria-hidden="true" />
          </Button>
        </div>
      ))}
      <Button
        type="button"
        variant="outline"
        size="sm"
        className="self-start"
        disabled={rows.length >= max}
        onClick={() => onChange([...rows, ""])}
      >
        <Plus aria-hidden="true" />
        {addLabel}
      </Button>
      {error ? (
        <p id={errorId} className="text-danger text-xs" role="alert">
          {error}
        </p>
      ) : null}
    </fieldset>
  );
}

/** The non-empty lines of a list field, trimmed and in lowercase. */
export function lines(values: readonly string[]): string[] {
  return values.map((v) => v.trim().toLowerCase()).filter((v) => v !== "");
}

const passwordAlphabet = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789";

/** A password made up here, easy to read out: 20 letters and digits in groups of five. */
export function makePassword(random: Uint8Array = crypto.getRandomValues(new Uint8Array(20))) {
  let out = "";
  random.forEach((b, i) => {
    if (i > 0 && i % 5 === 0) {
      out += "-";
    }
    out += passwordAlphabet[b % passwordAlphabet.length];
  });
  return out;
}

/** A password field, with a way to see it and to make one up. */
export function PasswordField({
  label,
  description,
  value,
  onChange,
  error,
  required,
}: {
  label: string;
  description?: ReactNode;
  value: string;
  onChange: (value: string) => void;
  error?: string | undefined;
  required?: boolean;
}) {
  const intl = useDesignIntl();
  const [shown, setShown] = useState(false);
  return (
    <Field
      label={label}
      description={description}
      error={error}
      required={required}
      requiredLabel={intl.formatMessage(designWords.formRequiredMark)}
      className="max-w-md"
    >
      {(control) => (
        <div className="flex items-center gap-2">
          <Input
            {...control}
            type={shown ? "text" : "password"}
            value={value}
            autoComplete="new-password"
            spellCheck={false}
            className="font-mono"
            onChange={(e) => onChange(e.target.value)}
          />
          <Button
            type="button"
            variant="ghost"
            size="icon"
            aria-label={intl.formatMessage(shown ? t("mail.form.hide") : t("mail.form.show"))}
            onClick={() => setShown((s) => !s)}
          >
            {shown ? <EyeOff aria-hidden="true" /> : <Eye aria-hidden="true" />}
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => {
              onChange(makePassword());
              setShown(true);
            }}
          >
            <RefreshCw aria-hidden="true" />
            {intl.formatMessage(t("mail.form.makePassword"))}
          </Button>
        </div>
      )}
    </Field>
  );
}

/** A size in MB as a form edits it: empty for none. */
export function numberOrUndefined(text: string): number | undefined {
  const n = Number(text.trim());
  return text.trim() === "" || !Number.isFinite(n) ? undefined : Math.round(n);
}
