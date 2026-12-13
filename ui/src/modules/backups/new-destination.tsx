import { Link, useNavigate } from "@tanstack/react-router";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { createResource } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent } from "@/design/components/ui/card";
import {
  Alert,
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { base, kindNames, useKeyState, useKind } from "./api";
import {
  type DestinationDraft,
  DestinationFields,
  draftProblem,
  draftSecrets,
  draftSpec,
  emptyDraft,
} from "./destination-fields";
import { m } from "./ids";
import { BackupsScreen, ScreenHeader, useBackupsChange } from "./parts";

/** A number input's value, or nothing when it is empty or not above zero. */
const positive = (text: string) => {
  const n = Number.parseInt(text, 10);
  return n > 0 ? n : undefined;
};

function NewDestinationScreen() {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const change = useBackupsChange();
  const kind = useKind(kindNames.destination).kind;
  const key = useKeyState();
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [draft, setDraft] = useState<DestinationDraft>(emptyDraft);
  const [upload, setUpload] = useState("");
  const [download, setDownload] = useState("");
  const [compression, setCompression] = useState("auto");
  const problem = draftProblem(draft);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!kind || problem) {
      return;
    }
    const up = positive(upload);
    const down = positive(download);
    const spec = {
      ...draftSpec(name.trim(), draft),
      ...(up ? { uploadKiB: up } : {}),
      ...(down ? { downloadKiB: down } : {}),
      ...(compression !== "auto" ? { compression: compression as "max" | "off" } : {}),
      ...(description.trim() ? { description: description.trim() } : {}),
    };
    const secrets = draftSecrets(draft);
    change.launch({
      title: intl.formatMessage(m("backups.dest.createTitle"), { name: spec.name }),
      description: intl.formatMessage(m("backups.dest.createHelp")),
      carriesSecrets: Object.keys(secrets).length > 0,
      send: (options) =>
        createResource(
          api,
          kind,
          {
            spec,
            scope: { level: "server" },
            ...(Object.keys(secrets).length > 0 ? { secrets } : {}),
          },
          options,
        ),
      onApplied: (applied) => {
        const id = applied.changes?.[0]?.id;
        void navigate({ to: id ? `${base}/destinations/${id}` : `${base}/destinations` });
      },
    });
  };
  return (
    <div className="mx-auto flex max-w-4xl flex-col gap-6">
      <ScreenHeader
        title={intl.formatMessage(m("backups.dest.newTitle"))}
        description={intl.formatMessage(m("backups.dest.newDescription"))}
        back={{
          to: `${base}/destinations`,
          label: intl.formatMessage(m("backups.destinations.title")),
        }}
      />
      {key.isError ? (
        <ErrorState
          title={intl.formatMessage(m("backups.key.failed"))}
          error={key.error}
          onRetry={() => void key.refetch()}
        />
      ) : null}
      {key.data && !key.data.exists ? (
        <Alert
          tone="warning"
          title={intl.formatMessage(m("backups.dest.keyFirst"))}
          actions={
            <Button asChild size="sm">
              <Link to={`${base}/key`}>{intl.formatMessage(m("backups.setup.key"))}</Link>
            </Button>
          }
        >
          {intl.formatMessage(m("backups.dest.keyFirstHelp"))}
        </Alert>
      ) : null}
      <Form className="flex flex-col gap-6" onSubmit={submit}>
        <Card>
          <CardContent className="flex flex-col gap-6">
            <Field
              label={intl.formatMessage(m("backups.dest.name"))}
              description={intl.formatMessage(m("backups.form.nameHelp"))}
            >
              <Input
                value={name}
                required
                pattern="[a-z][a-z0-9\-]{0,39}"
                placeholder={intl.formatMessage(m("backups.dest.namePlaceholder"))}
                onChange={(e) => setName(e.target.value.toLowerCase())}
              />
            </Field>
            <DestinationFields draft={draft} onChange={setDraft} />
            <Collapsible>
              <CollapsibleTrigger>
                {intl.formatMessage(m("backups.dest.limits"))}
              </CollapsibleTrigger>
              <CollapsibleContent className="mt-3 grid gap-4 sm:grid-cols-3">
                <Field
                  label={intl.formatMessage(m("backups.dest.upload"))}
                  description={intl.formatMessage(m("backups.dest.kibHelp"))}
                >
                  <Input
                    type="number"
                    min={0}
                    value={upload}
                    onChange={(e) => setUpload(e.target.value)}
                  />
                </Field>
                <Field
                  label={intl.formatMessage(m("backups.dest.download"))}
                  description={intl.formatMessage(m("backups.dest.kibHelp"))}
                >
                  <Input
                    type="number"
                    min={0}
                    value={download}
                    onChange={(e) => setDownload(e.target.value)}
                  />
                </Field>
                <Field
                  label={intl.formatMessage(m("backups.dest.compression"))}
                  description={intl.formatMessage(m("backups.dest.compressionHelp"))}
                >
                  <Select value={compression} onValueChange={setCompression}>
                    <SelectTrigger>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {(["auto", "max", "off"] as const).map((c) => (
                        <SelectItem key={c} value={c}>
                          {intl.formatMessage(m(`backups.dest.compression.${c}`))}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </Field>
              </CollapsibleContent>
            </Collapsible>
            <Field label={intl.formatMessage(m("backups.form.description"))}>
              <Input
                value={description}
                maxLength={200}
                onChange={(e) => setDescription(e.target.value)}
              />
            </Field>
          </CardContent>
        </Card>
        <div className="flex flex-wrap justify-end gap-2">
          <Button asChild variant="outline">
            <Link activeOptions={{ exact: true }} to={`${base}/destinations`}>
              {intl.formatMessage(m("backups.form.cancel"))}
            </Link>
          </Button>
          {/* Without the backup key, making it is what the page asks first. */}
          <Button
            type="submit"
            variant={key.data?.exists === false ? "outline" : "default"}
            disabled={!kind || name.trim() === "" || key.data?.exists === false || problem !== null}
          >
            {intl.formatMessage(m("backups.form.preview"))}
          </Button>
        </div>
      </Form>
      {change.dialog}
    </div>
  );
}

export default function NewDestination() {
  return (
    <BackupsScreen>
      <NewDestinationScreen />
    </BackupsScreen>
  );
}
