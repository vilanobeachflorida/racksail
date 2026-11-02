// The module's screens and its settings page, which load together the
// first time one of them opens, so the shell names one file for all of
// them rather than one for each.
export { default as Archives } from "./archives";
export { default as Browser } from "./browser";
export { default as Destination } from "./destination";
export { default as Destinations } from "./destinations";
export { default as Key } from "./key";
export { default as NewDestination } from "./new-destination";
export { default as Overview } from "./overview";
export { default as Policies } from "./policies";
export { default as Policy } from "./policy";
export { EditPolicy, NewPolicy } from "./policy-form";
export { default as Restores } from "./restores";
export { default as ServerRestore } from "./server-restore";
export { default as Settings } from "./settings";
export { default as Tests } from "./tests";
