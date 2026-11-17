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
}

/** Asks the assistant a question, opening it. */
export function askAssistant(question: string) {
  window.dispatchEvent(new CustomEvent<AskDetail>(askEvent, { detail: { question } }));
}
