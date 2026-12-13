import { Plus, Trash2 } from "lucide-react";
import { type FormEvent, useRef, useState } from "react";
import { type IntlShape, type MessageDescriptor, useIntl } from "react-intl";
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
import { Input, Textarea } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { toast } from "@/design/components/ui/toaster";
import { designMessages } from "@/design/messages";
import type { Theme } from "@/design/theme/types";
import { ApiError, type Problem, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage, errorMessageId } from "@/lib/errors";
import { themeMessages as tm } from "../screens/messages";
import { saveBlob } from "./live";

type ItemRequest = Schemas["ThemeCatalogItemRequest"];
type LicenseClass = ItemRequest["licenseClass"];
type FieldProblem = NonNullable<Problem["errors"]>[number];

interface Maintainer {
  /** Tells the rows apart while people add and remove them. */
  key: number;
  name: string;
  github: string;
}

/** The fields of the request the form shows problems with, the theme's included. */
const shownFields = [
  "theme",
  "summary",
  "description",
  "categories",
  "maintainers",
  "licenseClass",
  "homepage",
  "source",
];

const licenseClasses: readonly [LicenseClass, MessageDescriptor][] = [
  ["open-source", tm.themeItemOpenSource],
  ["free-to-use", tm.themeItemFreeToUse],
  ["proprietary", tm.themeItemProprietary],
];

/** A field's problem in the reader's language: its code's words, or the server's English. */
function problemText(intl: IntlShape, p: FieldProblem): string {
  const id = errorMessageId(p.code);
  if (!Object.hasOwn(intl.messages, id)) {
    return p.message;
  }
  const values: Record<string, string> = {};
  for (const [k, v] of Object.entries(p.params ?? {})) {
    values[k] = typeof v === "string" ? v : JSON.stringify(v);
  }
  return intl.formatMessage({ id }, values);
}

/**
 * The problems the panel found with an item, by the field of the request
 * they are about, such as summary or maintainers. The theme's own, and
 * those of the files it refers to, are all under theme.
 */
export function itemProblems(intl: IntlShape, error: unknown): Record<string, string[]> {
  const out: Record<string, string[]> = {};
  if (!(error instanceof ApiError)) {
    return out;
  }
  for (const p of error.problem.errors ?? []) {
    const location = p.location ?? "";
    if (!location.startsWith("body.")) {
      continue;
    }
    const top = location.slice("body.".length).split(/[.[]/)[0] ?? "";
    const field = top === "files" ? "theme" : top;
    out[field] = [...(out[field] ?? []), problemText(intl, p)];
  }
  return out;
}

/** Splits what was typed in the categories field into the categories. */
export function splitCategories(text: string): string[] {
  return text
    .split(",")
    .map((c) => c.trim())
    .filter((c) => c !== "");
}

/**
 * Makes a theme's catalog item: asks for what the item says besides the
 * theme, as every item of a catalog does, and saves the zip archive the
 * panel lays the item out in.
 */
export function ThemeCatalogItemDialog({
  theme,
  open,
  onOpenChange,
}: {
  theme: Theme;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const intl = useIntl();
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{intl.formatMessage(tm.themeItemTitle, { name: theme.name })}</DialogTitle>
          <DialogDescription>{intl.formatMessage(tm.themeItemDescription)}</DialogDescription>
        </DialogHeader>
        <ItemForm theme={theme} onDone={() => onOpenChange(false)} />
      </DialogContent>
    </Dialog>
  );
}

function ItemForm({ theme, onDone }: { theme: Theme; onDone: () => void }) {
  const intl = useIntl();
  const t = (d: MessageDescriptor, v?: Record<string, string | number>) => intl.formatMessage(d, v);
  const api = useApi();
  const [summary, setSummary] = useState("");
  const [description, setDescription] = useState(theme.description ?? "");
  const [categories, setCategories] = useState("");
  const rows = useRef(1);
  const [maintainers, setMaintainers] = useState<Maintainer[]>([
    { key: 0, name: theme.author ?? "", github: "" },
  ]);
  const [licenseClass, setLicenseClass] = useState<LicenseClass>("open-source");
  const [homepage, setHomepage] = useState("");
  const [source, setSource] = useState("");
  const [busy, setBusy] = useState(false);
  const [problems, setProblems] = useState<Record<string, string[]>>({});
  const [failure, setFailure] = useState("");

  const setMaintainer = (key: number, change: Partial<Maintainer>) =>
    setMaintainers((all) => all.map((m) => (m.key === key ? { ...m, ...change } : m)));
  const addMaintainer = () => {
    const key = rows.current++;
    setMaintainers((all) => [...all, { key, name: "", github: "" }]);
  };

  const make = async (event: FormEvent) => {
    event.preventDefault();
    setBusy(true);
    setProblems({});
    setFailure("");
    const named = splitCategories(categories);
    const body: ItemRequest = {
      theme,
      summary: summary.trim(),
      licenseClass,
      // A row left empty is no maintainer; a login may be typed with its @.
      maintainers: maintainers
        .map((m) => ({ name: m.name.trim(), github: m.github.trim().replace(/^@/, "") }))
        .filter((m) => m.name !== "" || m.github !== "")
        .map((m) => (m.github === "" ? { name: m.name } : m)),
      ...(description.trim() ? { description: description.trim() } : {}),
      ...(named.length > 0 ? { categories: named } : {}),
      ...(homepage.trim() ? { homepage: homepage.trim() } : {}),
      ...(source.trim() ? { source: source.trim() } : {}),
    };
    try {
      const archive = (await unwrap(
        api.POST("/api/v1/themes/catalog-items", { body, parseAs: "blob" }),
      )) as unknown as Blob;
      saveBlob(`${theme.id}-${theme.version}.zip`, archive);
      toast.success(t(tm.themeItemMade, { name: theme.name }));
      onDone();
    } catch (error) {
      const found = itemProblems(intl, error);
      setProblems(found);
      // What isn't about a field the form shows is said as a whole.
      const fields = Object.keys(found);
      if (fields.length === 0 || fields.some((f) => !shownFields.includes(f))) {
        setFailure(errorMessage(intl, error));
      }
      setBusy(false);
    }
  };

  const problem = (field: string) => problems[field]?.join(" ");
  return (
    <Form onSubmit={make} className="flex flex-col gap-4">
      {problems.theme ? (
        <Alert tone="danger" title={t(tm.themeItemThemeProblems)}>
          <ul className="list-disc ps-5">
            {problems.theme.map((p) => (
              <li key={p}>{p}</li>
            ))}
          </ul>
        </Alert>
      ) : null}
      <Field
        label={t(tm.themeItemSummary)}
        description={t(tm.themeItemSummaryHelp)}
        error={problem("summary")}
      >
        <Input
          value={summary}
          onChange={(e) => setSummary(e.target.value)}
          maxLength={160}
          required
          autoFocus
        />
      </Field>
      <Field label={t(tm.themeItemDescriptionField)} error={problem("description")}>
        <Textarea value={description} onChange={(e) => setDescription(e.target.value)} rows={3} />
      </Field>
      <Field
        label={t(tm.themeItemCategories)}
        description={t(tm.themeItemCategoriesHelp)}
        error={problem("categories")}
      >
        <Input
          value={categories}
          onChange={(e) => setCategories(e.target.value)}
          spellCheck={false}
          translate="no"
        />
      </Field>
      <fieldset className="flex flex-col gap-2">
        <legend className="font-medium text-sm">{t(tm.themeItemMaintainers)}</legend>
        <p className="text-muted-foreground text-xs">{t(tm.themeItemMaintainersHelp)}</p>
        {maintainers.map((m, i) => {
          const number = i + 1;
          return (
            <div key={m.key} className="flex items-end gap-2">
              <Input
                aria-label={t(tm.themeItemMaintainerName, { number })}
                value={m.name}
                onChange={(e) => setMaintainer(m.key, { name: e.target.value })}
                className="flex-1"
              />
              <Input
                aria-label={t(tm.themeItemMaintainerGitHub, { number })}
                placeholder="octocat"
                value={m.github}
                onChange={(e) => setMaintainer(m.key, { github: e.target.value })}
                spellCheck={false}
                translate="no"
                className="flex-1"
              />
              {maintainers.length > 1 ? (
                <Button
                  variant="ghost"
                  size="icon"
                  aria-label={t(tm.themeItemRemoveMaintainer, { number })}
                  onClick={() => setMaintainers((all) => all.filter((o) => o.key !== m.key))}
                >
                  <Trash2 aria-hidden="true" />
                </Button>
              ) : null}
            </div>
          );
        })}
        {problem("maintainers") ? (
          <p className="text-danger text-xs" role="alert">
            {problem("maintainers")}
          </p>
        ) : null}
        <div>
          <Button variant="outline" size="sm" onClick={addMaintainer}>
            <Plus aria-hidden="true" />
            {t(tm.themeItemAddMaintainer)}
          </Button>
        </div>
      </fieldset>
      <Field
        label={t(tm.themeItemLicenseClass)}
        description={t(tm.themeItemLicenseClassHelp, { license: theme.license })}
        error={problem("licenseClass")}
      >
        <Select value={licenseClass} onValueChange={(v) => setLicenseClass(v as LicenseClass)}>
          <SelectTrigger>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {licenseClasses.map(([value, label]) => (
              <SelectItem key={value} value={value}>
                {t(label)}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </Field>
      <Field
        label={t(tm.themeItemHomepage)}
        description={t(tm.themeItemAddressHelp)}
        error={problem("homepage")}
      >
        <Input
          type="url"
          value={homepage}
          onChange={(e) => setHomepage(e.target.value)}
          spellCheck={false}
        />
      </Field>
      <Field
        label={t(tm.themeItemSource)}
        description={t(tm.themeItemAddressHelp)}
        error={problem("source")}
      >
        <Input
          type="url"
          value={source}
          onChange={(e) => setSource(e.target.value)}
          spellCheck={false}
        />
      </Field>
      {failure ? <Alert tone="danger">{failure}</Alert> : null}
      <DialogFooter>
        <Button variant="outline" onClick={onDone} disabled={busy}>
          {t(designMessages.cancel)}
        </Button>
        <Button type="submit" busy={busy}>
          {t(tm.themeItemSubmit)}
        </Button>
      </DialogFooter>
    </Form>
  );
}
