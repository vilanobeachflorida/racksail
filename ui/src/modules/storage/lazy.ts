// The module's screens, its home card and its tab load through this small
// file. What the shell loads before it renders then names only this file,
// while the long list of files the screens need is here, loaded the first
// time one of them opens.
export const routes = () => import("./routes");
export const card = () => import("./card");
export const ownerTab = () => import("./owner-tab");
