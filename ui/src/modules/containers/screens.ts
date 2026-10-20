import { lazy } from "react";

// The shell's first load lists everything each of its lazy imports needs,
// to fetch it ahead; the module's screens need a lot, so the routes reach
// them through this small file instead, and a screen fetches what it needs
// from here once it opens.
export const AppsScreen = lazy(() => import("./apps"));
export const InstallScreen = lazy(() => import("./install"));
export const AppScreen = lazy(() => import("./app"));
export const StackScreen = lazy(() => import("./stack"));
export const EngineSettings = lazy(() => import("./engine"));
