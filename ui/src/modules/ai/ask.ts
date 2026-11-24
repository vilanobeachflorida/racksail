/**
 * The event that asks the assistant something from anywhere in the panel,
 * such as an "Explain this" button beside a log line, without depending on
 * the assistant module: whoever sends it needs only its name. The module's
 * overlay hands the question to the dock and opens it.
 */
export const askEvent = "racksail:assistant-ask";

export interface AskDetail {
  /** The question, or one of the assistant's slash commands, such as "/explain …". */
  question: string;
  /**
   * What the question is about, copied from the panel rather than written by
   * the person, such as log lines or an inbox item. It goes beside the
   * question, never into it, and the assistant reads it as data.
   */
  excerpt?: string;
}

/** Asks the assistant a question, about an excerpt of the panel's when there is one, opening it. */
export function askAssistant(question: string, excerpt?: string) {
  const detail: AskDetail = excerpt ? { question, excerpt } : { question };
  window.dispatchEvent(new CustomEvent<AskDetail>(askEvent, { detail }));
}
