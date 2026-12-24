import { useEffect, useRef } from "react";

function isEditable(target: EventTarget | null): boolean {
  return target instanceof HTMLElement && (target.isContentEditable || target.matches("input, textarea, select"));
}

// The single-character keys: "/" searches, j and k move through the list.
// Every other key keeps the browser's own behaviour.
export function useShortcuts({ enabled, onSearch, onStep }: { enabled: boolean; onSearch(): void; onStep(delta: 1 | -1, repeat: boolean): void }): void {
  const handlers = useRef({ onSearch, onStep });
  useEffect(() => { handlers.current = { onSearch, onStep }; });

  useEffect(() => {
    if (!enabled) return;
    function handleKeyDown(event: KeyboardEvent) {
      if (event.defaultPrevented || event.isComposing || event.keyCode === 229) return;
      if (event.metaKey || event.ctrlKey || event.altKey || isEditable(event.target)) return;
      if (event.key === "/") handlers.current.onSearch();
      else if (event.key === "j") handlers.current.onStep(1, event.repeat);
      else if (event.key === "k") handlers.current.onStep(-1, event.repeat);
      else return;
      event.preventDefault();
    }
    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, [enabled]);
}
