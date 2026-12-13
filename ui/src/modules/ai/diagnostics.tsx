import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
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
import { errorMessage } from "@/lib/errors";
import { type Check, checks, diagnose, type Report, useStatus } from "./api";
import { askAssistant } from "./ask";
import { MessageCard, useReportWords } from "./cards";
import { m } from "./ids";
import { AiScreen, NoModel, ScreenHeader } from "./parts";

// Nothing on this screen waits for approval, and a line to explain is
// asked about in the dock.
const reportActions = {
  waiting: false,
  busy: false,
  onApprove: () => {},
  onDeny: () => {},
  onExplain: (line: string) => askAssistant("/explain", line),
};

/**
 * The diagnostics engine without a model: a check of a site that is down
 * or slow, mail delivery, DNS, certificates, the disk or a migration, as a
 * structured report with links to its evidence, which the assistant can
 * then explain once it has a model.
 */
function Diagnostics() {
  const intl = useIntl();
  const api = useApi();
  const status = useStatus();
  const words = useReportWords();
  const noModel = status.data !== undefined && !status.data.configured;
  const [check, setCheck] = useState<Check>("site-down");
  const [target, setTarget] = useState("");
  const [running, setRunning] = useState(false);
  const [report, setReport] = useState<Report | null>(null);
  const [failure, setFailure] = useState<unknown>(null);
  const needs = checks.find((c) => c.check === check)?.target ?? "none";
  const run = async (e: FormEvent) => {
    e.preventDefault();
    setRunning(true);
    setFailure(null);
    try {
      setReport(await diagnose(api, check, needs === "none" ? undefined : target.trim()));
    } catch (err) {
      setFailure(err);
      setReport(null);
    } finally {
      setRunning(false);
    }
  };
  return (
    <div className="mx-auto flex max-w-3xl flex-col gap-6">
      <ScreenHeader
        title={intl.formatMessage(m("ai.diag.title"))}
        description={intl.formatMessage(m("ai.diag.description"))}
        back={{ to: "/ai", label: intl.formatMessage(m("ai.overview.title")) }}
      />
      <Form className="flex flex-wrap items-end gap-3" onSubmit={run}>
        <Field label={intl.formatMessage(m("ai.diag.check"))} className="w-64">
          <Select value={check} onValueChange={(v) => setCheck(v as Check)}>
            <SelectTrigger>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {checks.map((c) => (
                <SelectItem key={c.check} value={c.check}>
                  {intl.formatMessage(m("ai.diag.checkName"), {
                    check: c.check.replace(/-/g, "_"),
                  })}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </Field>
        {needs !== "none" ? (
          <Field
            label={intl.formatMessage(m("ai.diag.target"), { target: needs })}
            className="min-w-64 flex-1"
          >
            <Input value={target} required onChange={(e) => setTarget(e.target.value)} />
          </Field>
        ) : null}
        <Button type="submit" busy={running}>
          {intl.formatMessage(m("ai.diag.run"))}
        </Button>
      </Form>
      {status.isError ? (
        <ErrorState
          title={intl.formatMessage(m("ai.status.failed"))}
          error={status.error}
          onRetry={() => void status.refetch()}
        />
      ) : null}
      {noModel ? <NoModel note={intl.formatMessage(m("ai.diag.noModel"))} /> : null}
      {failure ? <Alert tone="danger">{errorMessage(intl, failure)}</Alert> : null}
      {report ? (
        <div className="flex flex-col gap-3">
          <MessageCard
            card={{ type: "report", title: report.title, id: report.id, data: report }}
            actions={reportActions}
          />
          {noModel ? null : (
            <Button
              variant="outline"
              className="w-fit"
              onClick={() =>
                askAssistant("/explain", `${words.title(report)}: ${words.summary(report)}`)
              }
            >
              {intl.formatMessage(m("ai.diag.ask"))}
            </Button>
          )}
        </div>
      ) : null}
    </div>
  );
}

export default function AiDiagnostics() {
  return (
    <AiScreen>
      <Diagnostics />
    </AiScreen>
  );
}
