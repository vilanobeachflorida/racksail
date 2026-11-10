// The module's screens and its home card load through this small file,
// so what the shell loads before it renders names only this one.
export const routes = () => import("./routes");
export const card = () => import("./card");
