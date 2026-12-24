import { useCallback, useSyncExternalStore } from "react";

// The one structural breakpoint. The stylesheets use the same condition.
export const WIDE_QUERY = "(min-width: 64em)";

function list(query: string): MediaQueryList | undefined {
  return typeof window !== "undefined" && typeof window.matchMedia === "function" ? window.matchMedia(query) : undefined;
}

// `fallback` is the answer without matchMedia (jsdom).
export function useMediaQuery(query: string, fallback: boolean): boolean {
  const subscribe = useCallback((notify: () => void) => {
    const media = list(query);
    media?.addEventListener("change", notify);
    return () => media?.removeEventListener("change", notify);
  }, [query]);
  return useSyncExternalStore(subscribe, () => list(query)?.matches ?? fallback, () => fallback);
}

export function useWide(): boolean {
  return useMediaQuery(WIDE_QUERY, true);
}
