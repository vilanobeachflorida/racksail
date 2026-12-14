import { Label as LabelPrimitive } from "radix-ui";
import {
  type ComponentProps,
  createContext,
  type ReactElement,
  type ReactNode,
  type SyntheticEvent,
  useContext,
  useEffect,
  useId,
  useState,
} from "react";
import { cn } from "@/lib/utils";

/** A label for a control. */
export function Label({ className, ...props }: ComponentProps<typeof LabelPrimitive.Root>) {
  return (
    <LabelPrimitive.Root
      data-slot="label"
      className={cn(
        "flex select-none items-center gap-2 font-medium text-sm leading-none peer-disabled:cursor-not-allowed peer-disabled:opacity-50",
        className,
      )}
      {...props}
    />
  );
}

interface FieldIds {
  control: string;
  description: string;
  error: string;
  hasDescription: boolean;
  hasError: boolean;
}

const FieldContext = createContext<FieldIds | null>(null);

/**
 * What a Form tells the fields in it. It lives here, not with Form, so a
 * field doesn't bring the form's words to screens without one.
 */
export interface FormChecks {
  /**
   * The panel's words for what the browser's checks find wrong with a
   * control, "" when nothing is, and undefined for what they don't check.
   */
  problem: (control: EventTarget) => string | undefined;
  /** Whether the form was held back, after which every field shows its problem. */
  tried: boolean;
  /**
   * How many times the form was sent: each time, its fields forget they
   * were left and what the browser's checks found, since the screen may
   * empty the form or go on to its next step.
   */
  round: number;
  /** Holds the form back while a field's own check finds a problem. */
  hold: (field: object) => () => void;
}

export const FormContext = createContext<FormChecks | null>(null);

/**
 * The attributes a control inside a Field needs: its id, and what describes
 * it and says it's invalid.
 */
export function useFieldControl(): {
  id?: string;
  "aria-describedby"?: string;
  "aria-invalid"?: true;
} {
  const field = useContext(FieldContext);
  if (!field) {
    return {};
  }
  const describedBy = [
    field.hasDescription ? field.description : null,
    field.hasError ? field.error : null,
  ]
    .filter(Boolean)
    .join(" ");
  return {
    id: field.control,
    ...(describedBy ? { "aria-describedby": describedBy } : {}),
    ...(field.hasError ? { "aria-invalid": true as const } : {}),
  };
}

export interface FieldProps {
  label: ReactNode;
  /** Help shown under the label, in plain words. */
  description?: ReactNode;
  /** What's wrong with the value and what to do, shown at once, as the server's reasons are. */
  error?: ReactNode;
  /**
   * What the screen's own check finds wrong with the value, shown once the
   * field is left or its form is sent, which it holds back meanwhile.
   */
  check?: ReactNode;
  /** Marks the field as required next to its label. */
  required?: boolean;
  /** Text marking a required field, translated by the caller. */
  requiredLabel?: string;
  /** The id of the control, when it needs a fixed one. */
  id?: string;
  className?: string;
  /**
   * The control. A function gets the attributes that connect it to the
   * label, help and error; an element can call useFieldControl instead.
   */
  children: ReactElement | ((control: ReturnType<typeof useFieldControl>) => ReactElement);
}

/** A label, a control, help text and an error message, connected for screen readers. */
export function Field({
  label,
  description,
  error,
  check,
  required,
  requiredLabel,
  id,
  className,
  children,
}: FieldProps) {
  const generated = useId();
  const form = useContext(FormContext);
  const round = form?.round ?? 0;
  // Both hold only for the round they were found in.
  const [leftIn, setLeftIn] = useState<number | null>(null);
  const [found, setFound] = useState({ round, problem: "" });
  const left = leftIn === round;
  // What the browser's checks find, in the panel's words: a form's fields
  // show it under themselves rather than in the browser's bubble.
  const own = found.round === round ? found.problem : "";
  const checked = filled(check);
  useEffect(() => (checked && form ? form.hold({}) : undefined), [checked, form]);
  const shown = filled(error) ? error : checked && (left || form?.tried) ? check : own;
  const base = id ?? `field-${generated}`;
  const ids: FieldIds = {
    control: base,
    description: `${base}-description`,
    error: `${base}-error`,
    hasDescription: filled(description),
    hasError: filled(shown),
  };
  const recheck = (e: SyntheticEvent) => {
    const problem = form?.problem(e.target);
    if (problem !== undefined) {
      setFound({ round, problem });
    }
  };
  return (
    <FieldContext value={ids}>
      {/* biome-ignore lint/a11y/noStaticElementInteractions: it only listens to its control, which people use as they would without it. */}
      <div
        data-slot="field"
        className={cn("flex flex-col gap-1.5", className)}
        onBlur={(e) => {
          setLeftIn(round);
          recheck(e);
        }}
        onInvalid={(e) => {
          if (form) {
            e.preventDefault();
            recheck(e);
          }
        }}
        onChange={(e) => {
          if (own || form?.tried) {
            recheck(e);
          }
        }}
      >
        <Label htmlFor={ids.control}>
          {label}
          {required ? (
            <span className="font-normal text-muted-foreground text-xs">{requiredLabel}</span>
          ) : null}
        </Label>
        {ids.hasDescription ? (
          <p id={ids.description} className="text-muted-foreground text-xs">
            {description}
          </p>
        ) : null}
        <FieldControl>{children}</FieldControl>
        {ids.hasError ? (
          <p id={ids.error} className="text-danger text-xs" role="alert">
            {shown}
          </p>
        ) : null}
      </div>
    </FieldContext>
  );
}

function FieldControl({ children }: { children: FieldProps["children"] }) {
  const control = useFieldControl();
  return typeof children === "function" ? children(control) : children;
}

function filled(value: ReactNode): boolean {
  return value !== undefined && value !== null && value !== "" && value !== false;
}
