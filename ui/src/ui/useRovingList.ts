import { useCallback, useRef, useState, type KeyboardEvent as ReactKeyboardEvent, type RefCallback } from "react";

interface RovingListOptions {
  ids: string[];
  selectedID?: string;
  onMove(id: string, repeat: boolean): void;
}

interface RowProps {
  tabIndex: 0 | -1;
  ref: RefCallback<HTMLElement>;
  onFocus(): void;
}

// A list of links as one tab stop. Put onKeyDown on the list element and
// spread rowProps(id) on each row.
export function useRovingList({ ids, selectedID, onMove }: RovingListOptions): {
  rowProps(id: string): RowProps;
  onKeyDown(event: ReactKeyboardEvent): void;
  focus(id: string): boolean;
} {
  const [lastFocused, setLastFocused] = useState<string>();
  const elements = useRef(new Map<string, HTMLElement>());
  const refs = useRef(new Map<string, RefCallback<HTMLElement>>());
  const stop = [selectedID, lastFocused].find((id) => id !== undefined && ids.includes(id)) ?? ids[0];

  // One stable callback per row, so a render does not detach every row.
  const refFor = useCallback((id: string) => {
    let ref = refs.current.get(id);
    if (!ref) {
      const created: RefCallback<HTMLElement> = (element) => {
        if (element) elements.current.set(id, element);
        else {
          elements.current.delete(id);
          if (refs.current.get(id) === created) refs.current.delete(id);
        }
      };
      ref = created;
      refs.current.set(id, ref);
    }
    return ref;
  }, []);

  const focus = useCallback((id: string) => {
    const element = elements.current.get(id);
    if (!element) return false;
    element.focus({ preventScroll: true });
    element.scrollIntoView?.({ block: "nearest" });
    return true;
  }, []);

  function onKeyDown(event: ReactKeyboardEvent) {
    if (event.defaultPrevented || event.nativeEvent.isComposing || event.keyCode === 229) return;
    if (event.ctrlKey || event.metaKey || event.altKey || event.shiftKey) return;
    const current = ids.findIndex((id) => elements.current.get(id)?.contains(event.target as Node));
    if (current < 0) return;
    const last = ids.length - 1;
    const targets: Record<string, number> = { ArrowDown: Math.min(last, current + 1), ArrowUp: Math.max(0, current - 1), Home: 0, End: last };
    const next = targets[event.key];
    if (next === undefined) return;
    event.preventDefault();
    if (next === current) return;
    focus(ids[next]);
    onMove(ids[next], event.repeat);
  }

  return {
    rowProps: (id) => ({ tabIndex: id === stop ? 0 : -1, ref: refFor(id), onFocus: () => setLastFocused(id) }),
    onKeyDown,
    focus,
  };
}
