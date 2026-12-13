import {
  type ComponentProps,
  type Ref,
  type SubmitEvent,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import type { IntlShape } from "react-intl";
import { useDesignIntl, words } from "@/design/words";
import { type FormChecks, FormContext } from "./field";

export interface FormProps extends Omit<ComponentProps<"form">, "noValidate" | "ref"> {
  ref?: Ref<HTMLFormElement>;
  /**
   * The server's reasons, by field, which the fields show themselves: when
   * new ones arrive, focus goes to the first field that has one.
   */
  problems?: Readonly<Record<string, unknown>> | undefined;
}

/**
 * A form that checks its fields as people leave them and again when it's
 * sent: the browser's checks, such as required fields and formats, in the
 * panel's words under each field rather than in the browser's bubbles, and
 * the screen's own, which fields take as their check. A form with problems
 * isn't sent; it says how many fields need attention and takes focus to the
 * first of them.
 */
export function Form({ onSubmit, problems, className, children, ref, ...props }: FormProps) {
  const intl = useDesignIntl();
  const own = useRef<HTMLFormElement | null>(null);
  const held = useRef(new Set<object>());
  const [tried, setTried] = useState(false);
  const [count, setCount] = useState(0);
  // Bumped to take focus to the first problem once it has rendered.
  const [focus, setFocus] = useState(0);

  const checks = useMemo<FormChecks>(
    () => ({
      problem: (control) => problemOf(intl, control),
      tried,
      hold: (field) => {
        held.current.add(field);
        return () => held.current.delete(field);
      },
    }),
    [intl, tried],
  );

  // Once it was sent, the summary counts what still needs attention, as
  // people fix it.
  useEffect(() => {
    if (tried && own.current) {
      setCount(needingAttention(own.current).length);
    }
  });
  useEffect(() => {
    if (focus > 0 && own.current) {
      needingAttention(own.current)[0]?.focus();
    }
  }, [focus]);
  // Only new reasons move focus, not the screen rendering again.
  const reasons = JSON.stringify(Object.keys(problems ?? {}).sort());
  useEffect(() => {
    if (reasons !== "[]") {
      setFocus((n) => n + 1);
    }
  }, [reasons]);

  const attach = useCallback(
    (form: HTMLFormElement | null) => {
      own.current = form;
      if (typeof ref === "function") {
        return ref(form);
      }
      if (ref) {
        ref.current = form;
      }
    },
    [ref],
  );

  const submit = (e: SubmitEvent<HTMLFormElement>) => {
    setTried(true);
    // Runs the browser's checks, whose findings the fields word themselves.
    const valid = e.currentTarget.checkValidity();
    if (!valid || held.current.size > 0) {
      e.preventDefault();
      setFocus((n) => n + 1);
      return;
    }
    onSubmit?.(e);
  };

  return (
    <form ref={attach} noValidate onSubmit={submit} className={className} {...props}>
      <FormContext value={checks}>
        {tried && count > 0 ? (
          <p
            role="alert"
            className="rounded-md border border-danger/40 bg-danger-subtle px-3 py-2 text-sm"
          >
            {intl.formatMessage(words.formHasProblems, { count })}
          </p>
        ) : null}
        {children}
      </FormContext>
    </form>
  );
}

type Checked = HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement;

function isChecked(el: unknown): el is Checked {
  return (
    el instanceof HTMLInputElement ||
    el instanceof HTMLTextAreaElement ||
    el instanceof HTMLSelectElement
  );
}

/**
 * The fields of a form that need attention, in the order they appear: those
 * showing a problem, and controls the browser's checks fail outside a field.
 */
function needingAttention(form: HTMLFormElement): HTMLElement[] {
  const found = new Set<HTMLElement>(form.querySelectorAll<HTMLElement>('[aria-invalid="true"]'));
  for (const el of form.elements) {
    if (isChecked(el) && el.willValidate && !el.validity.valid) {
      found.add(el);
    }
  }
  return [...found].sort((a, b) =>
    a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1,
  );
}

/** The panel's words for what the browser's checks find wrong with a control. */
function problemOf(intl: IntlShape, target: EventTarget): string | undefined {
  if (!isChecked(target) || !target.willValidate) {
    return undefined;
  }
  const c = target;
  const v = c.validity;
  const say = intl.formatMessage;
  const input = c instanceof HTMLInputElement ? c : undefined;
  switch (true) {
    case v.valid:
      return "";
    case v.valueMissing:
      return say(words.formRequired);
    case v.typeMismatch:
      return say(words.formFormat, {
        format: input?.type === "email" ? "email" : input?.type === "url" ? "uri" : "other",
      });
    case v.badInput:
      return say(words.formType, { expected: input?.type === "number" ? "number" : "other" });
    case v.tooShort:
      return say(words.formMinLength, { min: (c as HTMLInputElement).minLength });
    case v.tooLong:
      return say(words.formMaxLength, { max: (c as HTMLInputElement).maxLength });
    case v.rangeUnderflow:
      return say(words.formMinimum, { min: input?.min ?? "" });
    case v.rangeOverflow:
      return say(words.formMaximum, { max: input?.max ?? "" });
    case v.stepMismatch:
      return say(words.formMultipleOf, { step: input?.step ?? "" });
    case v.patternMismatch:
      return say(words.formPattern);
    case v.customError:
      return c.validationMessage;
    default:
      return say(words.formInvalid);
  }
}
