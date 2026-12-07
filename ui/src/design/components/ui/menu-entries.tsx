import { useRef } from "react";
import type { LoadedMenuProps, MenuEntry } from "./deferred-menu";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "./menu";
import { Tooltip } from "./tooltip";

function Entry({ entry, onDialog }: { entry: MenuEntry; onDialog: () => void }) {
  switch (entry.kind) {
    case "label":
      return <DropdownMenuLabel className={entry.className}>{entry.content}</DropdownMenuLabel>;
    case "separator":
      return <DropdownMenuSeparator />;
    case "radio":
      return (
        <DropdownMenuRadioGroup value={entry.value} onValueChange={entry.onValueChange}>
          {entry.options.map((o) => (
            <DropdownMenuRadioItem key={o.value} value={o.value}>
              {o.content}
            </DropdownMenuRadioItem>
          ))}
        </DropdownMenuRadioGroup>
      );
    case "item": {
      const select = entry.onSelect;
      return (
        <DropdownMenuItem
          asChild={entry.link}
          destructive={entry.destructive}
          {...(select
            ? {
                onSelect: () => {
                  if (entry.opensDialog) {
                    onDialog();
                  }
                  select();
                },
              }
            : {})}
        >
          {entry.content}
        </DropdownMenuItem>
      );
    }
  }
}

/**
 * A deferred menu once its code has loaded and its button was pressed: the
 * dropdown menu itself, open, with its button where the stand-in was.
 */
export default function LoadedMenu({
  trigger,
  tooltip,
  entries,
  align,
  contentClassName,
}: LoadedMenuProps) {
  // The menu gives focus back to its button once it has gone, which can be
  // after a dialog one of its items opened has taken focus, and would take
  // it from the dialog.
  const openingDialog = useRef(false);
  const button = <DropdownMenuTrigger asChild>{trigger}</DropdownMenuTrigger>;
  return (
    <DropdownMenu defaultOpen>
      {tooltip ? <Tooltip content={tooltip}>{button}</Tooltip> : button}
      <DropdownMenuContent
        align={align}
        className={contentClassName}
        onCloseAutoFocus={(event) => {
          if (openingDialog.current) {
            event.preventDefault();
            openingDialog.current = false;
          }
        }}
      >
        {entries.map((entry) => (
          <Entry
            key={entry.key}
            entry={entry}
            onDialog={() => {
              openingDialog.current = true;
            }}
          />
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
