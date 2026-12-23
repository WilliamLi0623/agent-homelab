import { useEffect, useLayoutEffect, useRef, type RefObject } from "react";

// Reports that the element leaves the page while focus is inside it. The
// caller decides where focus goes; without that it falls to <body>. The hook
// belongs in the component that leaves with the element: a parent hears of it
// only after the element is gone. React's strict mode runs the cleanup of a new
// element once without removing it, so the caller gets the element and can
// check that it has left.
export function useFocusLost(node: RefObject<HTMLElement | null>, onFocusLost: (element: HTMLElement) => void): void {
  const report = useRef(onFocusLost);
  useEffect(() => { report.current = onFocusLost; });
  useLayoutEffect(() => {
    const element = node.current;
    return () => { if (element?.contains(document.activeElement)) report.current(element); };
  }, [node]);
}
