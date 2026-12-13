import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { runAction } from "@/app/screens/resources/api";
import type { Kind } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { DialogFooter } from "@/design/components/ui/dialog";
import { Badge } from "@/design/components/ui/display";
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
import { useApi } from "@/lib/api/context";
import type { ResourceChange } from "@/lib/changes";
import type { Site } from "../api";
import { m } from "../messages";

/** The tools each stack offers, as the site's run action takes them. */
const stackTools: Record<string, readonly string[]> = {
  php: ["wp", "composer", "php", "artisan", "console", "drush"],
  apache: ["wp", "composer", "php", "artisan", "console", "drush"],
  node: ["npm", "npx", "node"],
  static: ["npm", "npx", "node", "bundle"],
  python: ["python", "uv"],
  ruby: ["bundle", "rails"],
};

/** The tools a site can run, in the order people reach for them. */
export function toolsOf(site: Site): readonly string[] {
  return stackTools[site.spec.stack ?? "static"] ?? [];
}

/**
 * Splits what someone typed into arguments the way the panel reads
 * commands: words apart, with quotes keeping spaces together and a
 * backslash keeping the next character as it is. Nothing else is special,
 * since no shell runs them. Returns undefined when a quote isn't closed.
 */
export function splitArgs(text: string): string[] | undefined {
  const out: string[] = [];
  let word = "";
  let inWord = false;
  let quote = "";
  for (let i = 0; i < text.length; i++) {
    const c = text.charAt(i);
    if (c === "\\" && quote !== "'" && i + 1 < text.length) {
      word += text.charAt(++i);
      inWord = true;
    } else if (quote) {
      if (c === quote) {
        quote = "";
      } else {
        word += c;
      }
    } else if (c === '"' || c === "'") {
      quote = c;
      inWord = true;
    } else if (/\s/.test(c)) {
      if (inWord) {
        out.push(word);
        word = "";
        inWord = false;
      }
    } else {
      word += c;
      inWord = true;
    }
  }
  if (quote) {
    return undefined;
  }
  if (inWord) {
    out.push(word);
  }
  return out;
}

interface RunOutput {
  exitCode?: number;
  output?: string;
}

/** What a tool printed, as a terminal would show it, with how it exited. */
function ToolOutput({ change }: { change: ResourceChange }) {
  const intl = useIntl();
  const out = (change.output ?? {}) as RunOutput;
  const code = out.exitCode ?? 0;
  return (
    <div className="flex flex-col gap-2">
      <Badge variant={code === 0 ? "success" : "danger"} className="w-fit">
        {intl.formatMessage(m("web.tools.exit"), { code })}
      </Badge>
      <pre className="max-h-96 overflow-auto whitespace-pre-wrap break-all rounded-lg border border-border bg-muted p-3 font-mono text-xs">
        {out.output || intl.formatMessage(m("web.tools.silent"))}
      </pre>
    </div>
  );
}

/**
 * Runs WP-CLI, Composer, npm or another tool of the site's stack in its
 * sandbox: the tool and its arguments, the preview, and what it printed
 * once it has run, which the dialog waits for.
 */
export function ToolRunner({
  site,
  kind,
  open,
  onOpenChange,
}: {
  site: Site;
  kind: Kind;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const tools = toolsOf(site);
  const flow = useChangeFlow({ keep: true });
  const [tool, setTool] = useState(tools[0] ?? "");
  const [typed, setTyped] = useState("");
  const [invalid, setInvalid] = useState(false);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const args = splitArgs(typed);
    if (!args) {
      setInvalid(true);
      return;
    }
    setInvalid(false);
    flow
      .preview({
        send: (options) => runAction(api, kind, site.id, "run", { tool, args }, options),
      })
      .catch(() => {});
  };
  const form = (
    <Form className="flex flex-col gap-4" onSubmit={submit}>
      <div className="grid gap-4 sm:grid-cols-[12rem_1fr]">
        <Field label={intl.formatMessage(m("web.tools.tool"))}>
          <Select value={tool} onValueChange={setTool}>
            <SelectTrigger>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {tools.map((t) => (
                <SelectItem key={t} value={t}>
                  {intl.formatMessage(m("web.tools.name"), { tool: t })}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </Field>
        <Field
          label={intl.formatMessage(m("web.tools.args"))}
          description={intl.formatMessage(m("web.tools.argsHelp"))}
          error={invalid ? intl.formatMessage(m("web.tools.unclosed")) : undefined}
        >
          <Input
            value={typed}
            autoComplete="off"
            spellCheck={false}
            className="font-mono"
            placeholder={tool === "wp" ? "plugin list" : tool === "composer" ? "install" : ""}
            onChange={(e) => setTyped(e.target.value)}
          />
        </Field>
      </div>
      <DialogFooter>
        <Button type="button" variant="ghost" onClick={() => onOpenChange(false)}>
          {intl.formatMessage(m("web.tools.cancel"))}
        </Button>
        <Button type="submit">{intl.formatMessage(m("web.tools.review"))}</Button>
      </DialogFooter>
    </Form>
  );
  return (
    <ChangeDialog
      open={open}
      onOpenChange={onOpenChange}
      title={intl.formatMessage(m("web.tools.title"), { name: site.spec.name })}
      description={intl.formatMessage(m("web.tools.help"))}
      flow={flow}
      form={form}
      renderOutput={(change) => <ToolOutput change={change} />}
    />
  );
}
