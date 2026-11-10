// The module's screens, its home card and its tabs on sites load through
// this small file. What the shell loads before it renders then names only
// this file, while the files the screens need are listed in routes.ts,
// which loads the first time one of them opens.
export const routes = () => import("./routes");
export const card = () => import("./card");
export const siteAnalytics = () => import("./site-analytics");
export const siteBots = () => import("./site-bots");
