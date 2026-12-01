import type { IntlShape } from "react-intl";
import type { SchemaFormProps } from "@/design/components/schema-form";
import { kindMessageId, kindText } from "./kinds";

/**
 * The words of a kind's fields in its catalogs, under
 * <module>.kinds.<name>.: fields.<path>, status.<path>, help.<path>,
 * placeholders.<path> for the example an empty field shows,
 * values.<path>.<value> for a field's choices, statusValues.<path>.<value>
 * for what a status field reports, groups.<name>, and the same under
 * actions.<name>. for an action's input. Only screens that show settings
 * load this file, so the first screen doesn't carry it.
 */

/**
 * A field's path as the catalogs name it, without the places of list
 * items: a form asks for disks[1].sizeGB, the catalogs have disks[].sizeGB.
 */
export function catalogPath(path: string): string {
  return path.replace(/\[\d+\]/g, "[]");
}

/** Where a field's choices are named: those of a list's items are the list's own. */
function choicesPath(path: string): string {
  return catalogPath(path).replace(/\[\]$/, "");
}

function message(intl: IntlShape, id: string): string | undefined {
  return Object.hasOwn(intl.messages, id) ? intl.formatMessage({ id }) : undefined;
}

/**
 * A field's label when a catalog has one, a spec field's or, with part
 * status, a status field's; screens fall back on the schema.
 */
export function fieldLabel(
  intl: IntlShape,
  kind: string,
  path: string,
  part: "fields" | "status" = "fields",
): string | undefined {
  return message(intl, kindMessageId(kind, `${part}.${catalogPath(path)}`));
}

/** What a form says under a field when a catalog has it; forms fall back on the schema's description. */
export function fieldHelp(intl: IntlShape, kind: string, path: string): string | undefined {
  return message(intl, kindMessageId(kind, `help.${catalogPath(path)}`));
}

/**
 * The example a form shows in an empty field when a catalog has one; forms
 * fall back on the hint's or the schema's.
 */
export function fieldPlaceholder(intl: IntlShape, kind: string, path: string): string | undefined {
  return message(intl, kindMessageId(kind, `placeholders.${catalogPath(path)}`));
}

/** The name of one of a field's choices when a catalog has one, such as a severity's. */
export function valueLabel(
  intl: IntlShape,
  kind: string,
  path: string,
  value: string,
): string | undefined {
  return message(intl, kindMessageId(kind, `values.${choicesPath(path)}.${value}`));
}

/** The name of what a status field reports, such as a disk's health, when a catalog has one. */
export function statusValueLabel(
  intl: IntlShape,
  kind: string,
  path: string,
  value: string,
): string | undefined {
  return message(intl, kindMessageId(kind, `statusValues.${choicesPath(path)}.${value}`));
}

/** A field group's name. */
export function groupLabel(intl: IntlShape, kind: string, group: string): string {
  return kindText(intl, kind, `groups.${group}`, group);
}

export type FormWords = Required<
  Pick<SchemaFormProps, "label" | "optionLabel" | "help" | "placeholder">
> &
  Pick<SchemaFormProps, "groupLabel">;

/**
 * What a form of a kind's settings takes from its catalogs: its fields'
 * labels, help and examples, their groups and choices.
 */
export function kindFormWords(intl: IntlShape, kind: string): FormWords {
  return {
    label: (field) => fieldLabel(intl, kind, field.path),
    help: (field) => fieldHelp(intl, kind, field.path),
    placeholder: (field) => fieldPlaceholder(intl, kind, field.path),
    groupLabel: (name) => groupLabel(intl, kind, name),
    optionLabel: (field, value) => valueLabel(intl, kind, field.path, value),
  };
}

/** What the form of an action's input takes from its kind's catalogs, under actions.<name>. */
export function actionFormWords(intl: IntlShape, kind: string, action: string): FormWords {
  const words = (part: string, path: string) =>
    message(intl, kindMessageId(kind, `actions.${action}.${part}.${path}`));
  return {
    label: (field) => words("fields", catalogPath(field.path)),
    help: (field) => words("help", catalogPath(field.path)),
    placeholder: (field) => words("placeholders", catalogPath(field.path)),
    optionLabel: (field, value) => words("values", `${choicesPath(field.path)}.${value}`),
  };
}

/**
 * One of the words of a module's settings, as its manifest declares them,
 * in its catalogs under <module>.settings.: a field's label, fields.<path>,
 * what a form says under it, help.<path>, the example it shows while
 * empty, placeholders.<path>, and the names of its choices,
 * values.<path>.<value>.
 */
export function moduleSettingWord(
  intl: IntlShape,
  module: string,
  part: "fields" | "help" | "placeholders" | "values",
  path: string,
): string | undefined {
  return message(intl, `${module}.settings.${part}.${path}`);
}

/** What the form of a module's settings takes from its catalogs. */
export function moduleSettingsWords(intl: IntlShape, module: string): FormWords {
  return {
    label: (field) => moduleSettingWord(intl, module, "fields", catalogPath(field.path)),
    help: (field) => moduleSettingWord(intl, module, "help", catalogPath(field.path)),
    placeholder: (field) =>
      moduleSettingWord(intl, module, "placeholders", catalogPath(field.path)),
    optionLabel: (field, value) =>
      moduleSettingWord(intl, module, "values", `${choicesPath(field.path)}.${value}`),
  };
}

/**
 * One of the words of a notification channel type built into the panel,
 * in the screens' catalog under app.notifications.types.<type>.: its
 * title and description, and its settings form's fields.<path>,
 * help.<path>, placeholders.<path> and values.<path>.<value>. A type an
 * add-on adds has none, and screens show the panel's English for it.
 */
export function channelTypeWord(intl: IntlShape, type: string, part: string): string | undefined {
  return message(intl, `app.notifications.types.${type}.${part}`);
}

/** What the form of a notification channel type's settings takes from the catalogs. */
export function channelTypeWords(intl: IntlShape, type: string): FormWords {
  const word = (part: string, path: string) => channelTypeWord(intl, type, `${part}.${path}`);
  return {
    label: (field) => word("fields", catalogPath(field.path)),
    help: (field) => word("help", catalogPath(field.path)),
    placeholder: (field) => word("placeholders", catalogPath(field.path)),
    optionLabel: (field, value) => word("values", `${choicesPath(field.path)}.${value}`),
  };
}

/** How a screen names the fields of what it shows, and the values they hold. */
export interface ValueWords {
  label: (path: string) => string | undefined;
  choice: (path: string, value: string) => string | undefined;
}

/** The words of a kind's settings. */
export function specWords(intl: IntlShape, kind: string): ValueWords {
  return {
    label: (path) => fieldLabel(intl, kind, path),
    choice: (path, value) => valueLabel(intl, kind, path, value),
  };
}

/** The words of what Racksail saw of a kind's resource. */
export function statusWords(intl: IntlShape, kind: string): ValueWords {
  return {
    label: (path) => fieldLabel(intl, kind, path, "status"),
    choice: (path, value) => statusValueLabel(intl, kind, path, value),
  };
}

/** The words of what an action answers with: actions.<name>.output.<path> and outputValues. */
export function outputWords(intl: IntlShape, kind: string, action: string): ValueWords {
  return {
    label: (path) =>
      message(intl, kindMessageId(kind, `actions.${action}.output.${catalogPath(path)}`)),
    choice: (path, value) =>
      message(
        intl,
        kindMessageId(kind, `actions.${action}.outputValues.${choicesPath(path)}.${value}`),
      ),
  };
}
