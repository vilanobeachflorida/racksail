/** One Server-Sent Event: its ID, name and data. */
export interface ServerEvent {
  id?: string;
  event: string;
  data: string;
}

/** Reads the events of a field block, as the EventSource standard parses them. */
export function parseBlock(block: string): ServerEvent | null {
  let event = "message";
  let id: string | undefined;
  const data: string[] = [];
  for (const line of block.split(/\r?\n/)) {
    if (line === "" || line.startsWith(":")) {
      continue;
    }
    const colon = line.indexOf(":");
    const field = colon < 0 ? line : line.slice(0, colon);
    let value = colon < 0 ? "" : line.slice(colon + 1);
    if (value.startsWith(" ")) {
      value = value.slice(1);
    }
    if (field === "event") {
      event = value;
    } else if (field === "data") {
      data.push(value);
    } else if (field === "id") {
      id = value;
    }
  }
  if (data.length === 0) {
    return null;
  }
  return { event, data: data.join("\n"), ...(id !== undefined ? { id } : {}) };
}

/**
 * Reads a stream of Server-Sent Events as it arrives, handing each one on,
 * until it ends or the signal aborts.
 */
export async function readEvents(
  body: ReadableStream<Uint8Array>,
  onEvent: (event: ServerEvent) => void,
  signal?: AbortSignal,
): Promise<void> {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let buffer = "";
  const abort = () => {
    reader.cancel().catch(() => {});
  };
  signal?.addEventListener("abort", abort);
  try {
    for (;;) {
      const { done, value } = await reader.read();
      buffer += decoder.decode(value ?? new Uint8Array(), { stream: !done });
      // Events end with a blank line.
      for (;;) {
        const end = buffer.search(/\r?\n\r?\n/);
        if (end < 0) {
          break;
        }
        const block = buffer.slice(0, end);
        buffer = buffer.slice(end).replace(/^\r?\n\r?\n/, "");
        const event = parseBlock(block);
        if (event) {
          onEvent(event);
        }
      }
      if (done || signal?.aborted) {
        break;
      }
    }
  } finally {
    signal?.removeEventListener("abort", abort);
  }
}
