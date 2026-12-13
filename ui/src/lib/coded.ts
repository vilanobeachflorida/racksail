import type { IntlShape } from "react-intl";
import { errorMessageId } from "./errors";
import { messageArguments } from "./events";

/**
 * Something the panel says in English, with the error code that translates
 * it and the values its message names: a resource's status or one of its
 * conditions, why part of the inbox couldn't be checked, or why a module
 * can't run here.
 */
export interface Coded {
  code?: string | null | undefined;
  message?: string | null | undefined;
  params?: Record<string, unknown> | null | undefined;
}

/**
 * What the panel says in the person's language: the message of its code,
 * error.<code>, with its values, unless the catalogs lack it or the values
 * lack one it names, and the panel's English otherwise. A value that is
 * itself coded, such as the reason inside a message, is said the same way.
 */
export function codedText(intl: IntlShape, { code, message, params }: Coded): string {
  const english = message ?? "";
  if (!code) {
    return english;
  }
  const id = errorMessageId(code);
  const text = intl.messages[id];
  if (typeof text !== "string") {
    return english;
  }
  const values: Record<string, string | number | boolean> = {};
  for (const [key, value] of Object.entries(params ?? {})) {
    values[key] =
      typeof value === "string" || typeof value === "number" || typeof value === "boolean"
        ? value
        : typeof (value as Coded | null)?.message === "string"
          ? codedText(intl, value as Coded)
          : JSON.stringify(value);
  }
  if (!messageArguments(text).every((name) => Object.hasOwn(values, name))) {
    return english;
  }
  return intl.formatMessage({ id }, values);
}
