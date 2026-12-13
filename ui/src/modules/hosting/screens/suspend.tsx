import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { runAction } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Textarea } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { useApi } from "@/lib/api/context";
import type { Customer } from "../api";
import { ChangeDialog } from "../change-dialog";
import { useHostingKind } from "../components";
import { m } from "../ids";

/** Why an account can be suspended, as the suspend action takes it. */
export const suspensionReasons = ["billing", "abuse", "requested", "over_limit", "other"] as const;

/**
 * Suspends an account, asking why in the person's language and what the
 * customer and the visitors of its sites are told.
 */
export function SuspendDialog({
  customer,
  open,
  onOpenChange,
}: {
  customer: Customer;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const intl = useIntl();
  const t = intl.formatMessage;
  const api = useApi();
  const kind = useHostingKind("hosting.customer");
  const [reason, setReason] = useState<string>("billing");
  const [message, setMessage] = useState("");
  const flow = useChangeFlow();
  const close = (next: boolean) => {
    if (!next) {
      setReason("billing");
      setMessage("");
    }
    onOpenChange(next);
  };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!kind) {
      return;
    }
    const input = { reason, ...(message.trim() ? { message: message.trim() } : {}) };
    flow
      .preview({ send: (options) => runAction(api, kind, customer.id, "suspend", input, options) })
      .catch(() => {});
  };
  const form = (
    <Form className="flex flex-col gap-4" onSubmit={submit}>
      <Field label={t(m("hosting.suspend.reason"))} required>
        {(control) => (
          <Select value={reason} onValueChange={setReason}>
            <SelectTrigger {...control}>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {suspensionReasons.map((r) => (
                <SelectItem key={r} value={r}>
                  {t(m("hosting.reason"), { reason: r })}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        )}
      </Field>
      <Field
        label={t(m("hosting.suspend.message"))}
        description={t(m("hosting.suspend.messageHelp"))}
      >
        <Textarea
          value={message}
          maxLength={500}
          rows={3}
          onChange={(e) => setMessage(e.target.value)}
        />
      </Field>
      <div className="flex justify-end gap-2">
        <Button type="button" variant="outline" onClick={() => close(false)}>
          {t(m("hosting.cancel"))}
        </Button>
        <Button type="submit" disabled={!kind}>
          {t(m("hosting.preview"))}
        </Button>
      </div>
    </Form>
  );
  return (
    <ChangeDialog
      open={open}
      onOpenChange={close}
      title={t(m("hosting.action"), { action: "suspend" })}
      description={t(m("hosting.suspend.description"))}
      flow={flow}
      form={form}
    />
  );
}
