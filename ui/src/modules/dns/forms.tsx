import { useEffect, useState } from "react";
import { useIntl } from "react-intl";
import { Field } from "@/design/components/ui/field";
import { Input, Textarea } from "@/design/components/ui/input";
import { m } from "./i18n";
import { splitList } from "./model";

/** A whole number from what was typed, or undefined when it is empty or isn't one. */
export function wholeNumber(text: string): number | undefined {
  const t = text.trim();
  if (!/^\d+$/.test(t)) {
    return undefined;
  }
  const n = Number(t);
  return Number.isSafeInteger(n) ? n : undefined;
}

/** Text for a number input: the number, or nothing. */
export function numberText(n: number | null | undefined): string {
  return n === undefined || n === null || n === 0 ? "" : String(n);
}

/** A list as one item per line, for a textarea. */
export function listText(list: readonly string[] | null | undefined): string {
  return (list ?? []).join("\n");
}

/**
 * A form's values that start from what a resource has, and start again
 * when it changes elsewhere while nothing was typed.
 */
export function useFormState<T>(from: () => T, source: unknown) {
  const [value, setValue] = useState(from);
  const [seen, setSeen] = useState(source);
  const [dirty, setDirty] = useState(false);
  useEffect(() => {
    if (source !== seen && !dirty) {
      setSeen(source);
      setValue(from());
    }
  }, [source, seen, dirty, from]);
  return {
    value,
    dirty,
    set: (next: Partial<T>) => {
      setDirty(true);
      setValue((current) => ({ ...current, ...next }));
    },
    /** Takes what the resource has again, as after it was saved. */
    reset: () => {
      setDirty(false);
      setSeen(source);
      setValue(from());
    },
  };
}

/** A number of seconds, days or the like, with what it means when left empty. */
export function NumberField({
  label,
  description,
  value,
  onChange,
  placeholder,
  error,
  className,
}: {
  label: string;
  description?: string;
  value: string;
  onChange: (value: string) => void;
  placeholder?: string;
  error?: string;
  className?: string;
}) {
  return (
    <Field
      label={label}
      {...(description ? { description } : {})}
      {...(error ? { error } : {})}
      {...(className ? { className } : {})}
    >
      <Input
        value={value}
        onChange={(e) => onChange(e.target.value)}
        inputMode="numeric"
        className="max-w-48"
        {...(placeholder ? { placeholder } : {})}
      />
    </Field>
  );
}

/** A list of addresses or names, one per line. */
export function ListField({
  label,
  description,
  value,
  onChange,
  placeholder,
  error,
}: {
  label: string;
  description?: string;
  value: string;
  onChange: (value: string) => void;
  placeholder?: string;
  error?: string;
}) {
  return (
    <Field label={label} {...(description ? { description } : {})} {...(error ? { error } : {})}>
      <Textarea
        value={value}
        onChange={(e) => onChange(e.target.value)}
        rows={3}
        spellCheck={false}
        autoCapitalize="none"
        translate="no"
        className="max-w-md font-mono"
        {...(placeholder ? { placeholder } : {})}
      />
    </Field>
  );
}

/** Whether every item of a list is a number when the field needs one. */
export function invalidNumber(text: string): boolean {
  return text.trim() !== "" && wholeNumber(text) === undefined;
}

/** The error a number field shows when what was typed isn't a whole number. */
export function useNumberError() {
  const intl = useIntl();
  return (text: string) =>
    invalidNumber(text) ? intl.formatMessage(m("dns.form.notNumber")) : undefined;
}

/** A list from a textarea, or undefined when it is empty. */
export function listOf(text: string): string[] | undefined {
  const list = splitList(text);
  return list.length > 0 ? list : undefined;
}
