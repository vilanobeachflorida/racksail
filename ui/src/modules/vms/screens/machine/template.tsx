import { useState } from "react";
import { useIntl } from "react-intl";
import { createResource } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import { useApi } from "@/lib/api/context";
import { type Machine, useVmsKinds } from "../../api";
import type { Change } from "../../change";
import { m } from "../../m";
import { templateFromSpec } from "../../wizard";

/** Keeps a machine's settings as a template of its owner's, for the wizard to offer. */
export function SaveTemplateDialog({
  machine,
  change,
  onClose,
}: {
  machine: Machine;
  change: Change;
  onClose: () => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const kinds = useVmsKinds();
  const [name, setName] = useState(machine.spec.name);
  const [description, setDescription] = useState(machine.spec.description ?? "");
  const kind = kinds.template;
  const ready = name.trim() !== "" && kind !== undefined;
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) {
          onClose();
        }
      }}
    >
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {intl.formatMessage(m("vms.template.title"), { name: machine.spec.name })}
          </DialogTitle>
          <DialogDescription>{intl.formatMessage(m("vms.template.help"))}</DialogDescription>
        </DialogHeader>
        <Form
          className="flex flex-col gap-4"
          onSubmit={(e) => {
            e.preventDefault();
            if (!ready || !kind) {
              return;
            }
            const spec = templateFromSpec(machine.spec, name.trim(), description.trim());
            onClose();
            change.start(
              { title: intl.formatMessage(m("vms.template.reviewTitle"), { name: name.trim() }) },
              (options) =>
                createResource(
                  api,
                  kind,
                  {
                    spec,
                    scope: {
                      level: machine.scope.level,
                      ...(machine.scope.id ? { id: machine.scope.id } : {}),
                    },
                  },
                  options,
                ),
            );
          }}
        >
          <Field label={intl.formatMessage(m("vms.template.name"))}>
            <Input value={name} onChange={(e) => setName(e.target.value)} />
          </Field>
          <Field label={intl.formatMessage(m("vms.template.description"))}>
            <Input value={description} onChange={(e) => setDescription(e.target.value)} />
          </Field>
          <DialogFooter>
            <Button variant="outline" onClick={onClose}>
              {intl.formatMessage(m("vms.migrate.cancel"))}
            </Button>
            <Button type="submit" disabled={!ready}>
              {intl.formatMessage(m("vms.template.preview"))}
            </Button>
          </DialogFooter>
        </Form>
      </DialogContent>
    </Dialog>
  );
}
