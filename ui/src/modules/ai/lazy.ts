// The dock's panel, the module's screens and its overlay load through this
// small file, so what the shell loads before it renders names only this
// file, and the files the screens need load the first time one opens.
export const routes = () => import("./routes");
export const panel = () => import("./panel");
export const overlay = () => import("./overlay");
