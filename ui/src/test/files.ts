import { File as NodeFile } from "node:buffer";

/**
 * A file that a test has the panel send. It goes out in a Request, which is
 * Node's, and so is this file: not every version of Vitest can hand on what
 * is in one of jsdom's.
 */
export function fileToSend(
  content: string | Uint8Array,
  name = "file.bin",
  options?: FilePropertyBag,
): File {
  return new NodeFile([content], name, options) as unknown as File;
}
