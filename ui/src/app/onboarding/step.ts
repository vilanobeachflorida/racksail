import type { Wizard } from "./api";

/** What every step of the wizard gets. */
export interface StepProps {
  wizard: Wizard;
  /** Marks the step done and opens the next one. */
  onDone: () => void;
  /** Finishes the wizard, so the panel stops offering it. */
  onFinish: () => void;
}
