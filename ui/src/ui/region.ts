import type { UIErrorLike } from "./errors";

// Loading, empty and failed exclude each other by type. `failed` is the last
// refresh that failed while older data stays on screen.
export type Region<T> =
  | { phase: "loading" }
  | { phase: "error"; error: UIErrorLike }
  | { phase: "ready"; data: T; loadedAt: number; failed?: UIErrorLike };
