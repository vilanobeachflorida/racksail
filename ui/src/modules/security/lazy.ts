// The module's screens, its home card and its tab load through this small
// file, so what the shell loads before it renders names only this one.
export const routes = () => import("./routes");
export const card = () => import("./card");
export const tab = () => import("./tab");
