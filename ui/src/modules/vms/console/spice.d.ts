/*
 * The parts of spice-html5, the SPICE project's client for the browser,
 * that the console uses. It ships as JavaScript modules without types.
 */
declare module "@spice-project/spice-html5/src/main.js" {
  export interface SpiceOptions {
    /** The WebSocket each of the session's channels connects to. */
    uri: string;
    password: string;
    /** The element the screen's canvas goes in, by id. */
    screen_id: string;
    /** An element the client writes its messages to, by id. */
    message_id?: string;
    onerror?: (error: unknown) => void;
    onsuccess?: () => void;
    onagent?: (connection: SpiceMainConn) => void;
  }

  export class SpiceMainConn {
    constructor(options: SpiceOptions);
    stop(): void;
  }

  export function sendCtrlAltDel(connection: SpiceMainConn): void;
  export function handle_resize(event?: Event): void;
  export function resize_helper(connection: SpiceMainConn): void;
}
