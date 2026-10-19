import { type ChangeEvent, useState } from "react";
import { useIntl } from "react-intl";
import type { Kind } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Input, Textarea } from "@/design/components/ui/input";
import { useApi } from "@/lib/api/context";
import { importTemplate } from "./api";
import { AppForm } from "./app-form";
import { ProblemAlert } from "./components";
import { messages as m } from "./messages";
import { type AppDraft, draftFromSpec, type Owner } from "./model";

/** What a template became, and what the panel says to look at. */
interface Imported {
  draft: AppDraft;
  warnings: string[];
  /** Opens the form afresh for each template read. */
  key: number;
}

/**
 * An app from an Unraid Docker template: the panel turns the template into
 * the app's settings, which the app form then shows to check and change
 * before the change is reviewed.
 */
export function TemplateForm({
  kind,
  networkKind,
  owner,
  onCancel,
}: {
  kind: Kind;
  networkKind: Kind | undefined;
  owner: Owner;
  onCancel: () => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const [xml, setXml] = useState("");
  const [reading, setReading] = useState(false);
  const [tried, setTried] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [imported, setImported] = useState<Imported | null>(null);

  const read = async () => {
    setTried(true);
    setError(null);
    if (xml.trim() === "") {
      return;
    }
    setReading(true);
    try {
      const app = await importTemplate(api, xml, owner);
      setImported((was) => ({
        draft: draftFromSpec(app.spec, app.secrets ?? {}),
        warnings: app.warnings ?? [],
        key: (was?.key ?? 0) + 1,
      }));
    } catch (err) {
      setError(err);
    } finally {
      setReading(false);
    }
  };

  const choose = async (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    if (file) {
      setXml(await file.text());
    }
  };

  if (imported) {
    return (
      <AppForm
        key={imported.key}
        kind={kind}
        networkKind={networkKind}
        owner={owner}
        initial={imported.draft}
        onCancel={onCancel}
        before={
          <div className="flex flex-col gap-3">
            <Alert tone="info">{intl.formatMessage(m.templateImported)}</Alert>
            {imported.warnings.length > 0 ? (
              <Alert tone="warning" title={intl.formatMessage(m.templateWarnings)}>
                <ul className="list-disc ps-5">
                  {imported.warnings.map((w) => (
                    <li key={w}>{w}</li>
                  ))}
                </ul>
              </Alert>
            ) : null}
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="self-start"
              onClick={() => setImported(null)}
            >
              {intl.formatMessage(m.templateAgain)}
            </Button>
          </div>
        }
      />
    );
  }
  return (
    <div className="flex flex-col gap-4">
      {error ? <ProblemAlert error={error} /> : null}
      <Field
        label={intl.formatMessage(m.template)}
        description={intl.formatMessage(m.templateHelp)}
        error={tried && xml.trim() === "" ? intl.formatMessage(m.templateMissing) : undefined}
      >
        <Textarea
          value={xml}
          onChange={(e) => setXml(e.target.value)}
          spellCheck={false}
          translate="no"
          className="font-mono"
          rows={10}
          placeholder="<Container>…</Container>"
        />
      </Field>
      <Field label={intl.formatMessage(m.templateFile)}>
        <Input
          type="file"
          accept=".xml,application/xml,text/xml"
          onChange={(e) => void choose(e)}
          className="max-w-md"
        />
      </Field>
      <div className="flex flex-wrap gap-2">
        <Button type="button" disabled={reading} onClick={() => void read()}>
          {intl.formatMessage(reading ? m.templateReading : m.templateRead)}
        </Button>
        <Button type="button" variant="outline" onClick={onCancel}>
          {intl.formatMessage(m.cancel)}
        </Button>
      </div>
    </div>
  );
}
