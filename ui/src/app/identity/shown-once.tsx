import type { ReactNode } from "react";
import { useIntl } from "react-intl";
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
import { t } from "./messages";

/**
 * Shows something the panel only shows once, such as a new API token, and
 * asks the person to keep it before closing.
 */
export function ShownOnce({
  open,
  title,
  description,
  children,
  onClose,
}: {
  open: boolean;
  title: ReactNode;
  description: ReactNode;
  children: ReactNode;
  onClose: () => void;
}) {
  const intl = useIntl();
  return (
    <Dialog open={open} onOpenChange={(next) => (next ? undefined : onClose())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        <div className="flex flex-col gap-4">
          {children}
          <Alert tone="warning">{intl.formatMessage(t.shownOnce)}</Alert>
        </div>
        <DialogFooter>
          <Button onClick={onClose}>{intl.formatMessage(t.keptIt)}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
