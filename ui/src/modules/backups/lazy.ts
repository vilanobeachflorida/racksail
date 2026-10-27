// The module's screens, its home card, its tab and its settings page load
// through this small file. What the shell loads before it renders then
// names only this file, while the long list of files the screens need is
// in routes.ts, loaded the first time one of them opens.
export const routes = () => import("./routes");
export const card = () => import("./card");
export const tab = () => import("./tab");
