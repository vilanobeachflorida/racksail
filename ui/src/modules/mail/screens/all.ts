// Every screen of the module, loaded together the first time one shows,
// so the module's entry, which the shell loads first, names one chunk.

export { default as Sending } from "../settings/sending";
export { default as ServerSettings } from "../settings/server";
export { default as WebmailSettings } from "../settings/webmail";
export { default as Aliases, NewAlias } from "./aliases";
export { default as Autoresponders, NewAutoresponder } from "./autoresponders";
export { default as Deliverability } from "./deliverability";
export { default as Domain } from "./domain";
export { default as Filters, NewFilter } from "./filters";
export { default as Mailbox } from "./mailbox";
export { default as Mailboxes } from "./mailboxes";
export { default as NewDomain } from "./new-domain";
export { default as NewMailbox } from "./new-mailbox";
export { default as Overview } from "./overview";
export { default as Queue } from "./queue";
export { default as Reports } from "./reports";
export { default as Spam } from "./spam";
export { default as Trace } from "./trace";
