import { useNavigate } from "@tanstack/react-router";
import { FileUp } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Field } from "@/design/components/ui/field";
import { Input, Textarea } from "@/design/components/ui/input";
import { useApi } from "@/lib/api/context";
import { importWorkflow, ownerScope, paths } from "../api";
import {
  BackLink,
  Gate,
  m,
  OwnerField,
  useChange,
  useDefaultOwner,
  withScreenMessages,
} from "../parts";

/**
 * Brings a workflow in from YAML, as exported from this panel or another:
 * one of the same name where it goes is updated rather than added twice.
 */
function ImportScreen() {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const fallback = useDefaultOwner();
  const [yaml, setYaml] = useState("");
  const [owner, setOwner] = useState<string | null>(null);
  const place = owner ?? fallback.place;
  const change = useChange({ onApplied: () => void navigate({ to: paths.workflows }) });
  const pick = (file: File | undefined) => {
    if (file) {
      void file.text().then(setYaml);
    }
  };
  const submit = () =>
    change.start(
      intl.formatMessage(m("automations.import.change")),
      intl.formatMessage(m("automations.import.changeDescription")),
      {
        send: (options) => importWorkflow(api, { yaml, scope: ownerScope(place) }, options),
      },
    );
  return (
    <Gate pending={false} error={null} failed={intl.formatMessage(m("automations.import.title"))}>
      <div className="mx-auto flex max-w-3xl flex-col gap-6">
        <header className="flex flex-col gap-3">
          <BackLink to={paths.workflows}>{intl.formatMessage(m("automations.back"))}</BackLink>
          <div className="flex flex-col gap-1">
            <h1 className="font-semibold text-2xl">
              {intl.formatMessage(m("automations.import.title"))}
            </h1>
            <p className="text-muted-foreground">
              {intl.formatMessage(m("automations.import.description"))}
            </p>
          </div>
        </header>
        <Field label={intl.formatMessage(m("automations.import.file"))}>
          <Input
            type="file"
            accept=".yaml,.yml,application/yaml,text/yaml"
            onChange={(e) => pick(e.target.files?.[0])}
          />
        </Field>
        <Field
          label={intl.formatMessage(m("automations.import.yaml"))}
          description={intl.formatMessage(m("automations.import.yamlHelp"))}
        >
          <Textarea
            className="font-mono text-xs"
            rows={16}
            value={yaml}
            spellCheck={false}
            onChange={(e) => setYaml(e.target.value)}
          />
        </Field>
        <OwnerField value={place} onChange={setOwner} />
        <div>
          <Button onClick={submit} disabled={yaml.trim() === "" || place === ""}>
            <FileUp aria-hidden="true" />
            {intl.formatMessage(m("automations.import.preview"))}
          </Button>
        </div>
        {change.dialog}
      </div>
    </Gate>
  );
}

export default withScreenMessages(ImportScreen);
