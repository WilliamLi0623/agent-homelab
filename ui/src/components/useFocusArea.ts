import { useLayoutEffect, useRef, type FocusEvent } from "react";

// Props for an element whose controls come and go. A control that disappears
// with the state it acted on must not drop the focus to the top of the page:
// the element around it takes it, or what `take` names.
export function useFocusArea<T extends HTMLElement = HTMLDivElement>(take = (area: T | null) => area?.focus({ preventScroll: true })) {
  const ref = useRef<T>(null);
  const hadFocus = useRef(false);
  useLayoutEffect(() => {
    if (hadFocus.current && document.activeElement === document.body) take(ref.current);
    hadFocus.current = Boolean(ref.current?.contains(document.activeElement));
  });
  return {
    ref,
    tabIndex: -1,
    onFocus: () => { hadFocus.current = true; },
    onBlur: (event: FocusEvent<T>) => { hadFocus.current = event.currentTarget.contains(event.relatedTarget); },
  };
}
