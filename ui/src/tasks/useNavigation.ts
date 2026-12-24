import { useEffect, useLayoutEffect, useRef, useState, type MouseEvent, type RefObject } from "react";
import { DETAIL_HEADING_ID } from "../contracts";
import { formatHash, isStateHash, parseHash, type HashState, type TaskFilterState } from "../hash";
import { paneHistory } from "../ui/paneHistory";
import { NEW_TASK_HEADING_ID } from "./NewTaskView";

export type Pane = "list" | "detail" | "new";
export type Route = Pick<HashState, "task" | "view">;
export interface Filters { repo: string; state: TaskFilterState; query: string }

// Where focus goes once the pane it belongs to is on screen.
interface Goal { pane: Pane; row?: string; top?: number }

const HEADINGS: Record<Pane, string> = { list: "page-title", detail: DETAIL_HEADING_ID, new: NEW_TASK_HEADING_ID };
const DOUBLE_TAP_MS = 500;

const filtersOf = (hash: HashState): Filters => ({ repo: hash.repo ?? "", state: hash.state ?? "all", query: hash.q ?? "" });
const hashOf = (route: Route, filters: Filters) => formatHash({ ...route, repo: filters.repo, state: filters.state, q: filters.query });

function scrollPage(top: number) {
  document.documentElement.scrollTop = top;
}

// The hash holds the console state, so skip links move focus themselves.
export function skipTo(event: MouseEvent, id: string) {
  event.preventDefault();
  const target = document.getElementById(id);
  target?.scrollIntoView?.();
  target?.focus({ preventScroll: true });
}

export interface Navigation {
  route: Route;
  filters: Filters;
  setFilters(next: Partial<Filters>): void;
  // What is shown: beside the list on a wide page, instead of it on a narrow one.
  pane: Pane;
  // Opens a task or the form. `focus` names the pane whose heading takes focus.
  // Safe to call from a late reply.
  go(next: Route, focus?: Pane): void;
  showList(): void;
  // Selects the first task without a user action.
  preselect(id: string): void;
  // The pane on screen now, for a late reply.
  current(): { pane: Pane; route: Route };
  hrefFor(id: string): string;
}

// The URL is the location: this hook owns the hash, the history entries, and
// the focus and scroll position that go with a change of pane.
export function useNavigation({ wide, writable, focusRow }: { wide: boolean; writable: boolean; focusRow: RefObject<(id: string) => boolean> }): Navigation {
  const [initial] = useState(() => parseHash(window.location.hash));
  const [route, setRoute] = useState<Route>({ task: initial.task, view: initial.view });
  const [filters, setFilters] = useState<Filters>(() => filtersOf(initial));
  const paneOf = (at: Route): Pane => (writable && at.view === "new" ? "new" : at.task ? "detail" : "list");
  const pane = paneOf(route);

  const goal = useRef<Goal | undefined>(undefined);
  const opened = useRef<{ row?: string; top: number }>({ top: 0 });
  const wentBackAt = useRef(-Infinity);
  const stateHash = useRef("");
  // What the listeners and late replies need from the last render.
  const live = useRef({ wide, pane, paneOf, route, filters });
  useLayoutEffect(() => { live.current = { wide, pane, paneOf, route, filters }; });

  function go(next: Route, focus?: Pane) {
    const now = live.current;
    const hash = hashOf(next, now.filters);
    if (!now.wide && now.pane === "list") {
      // A new history entry, so that the phone's Back returns to the list.
      opened.current = { row: next.view ? undefined : next.task, top: document.documentElement.scrollTop };
      // The entry to come back to must hold the list's state: going back to a
      // plain anchor would show the task again.
      if (!isStateHash(window.location.hash)) paneHistory.replace(hashOf({}, now.filters));
      paneHistory.open(hash);
    } else paneHistory.replace(hash);
    goal.current = focus && { pane: focus };
    setRoute(next);
    scrollPage(0);
  }

  function showList() {
    if (wide) goal.current = { pane: "list" };
    else {
      // A second tap before the browser went back would leave the site.
      if (Date.now() - wentBackAt.current < DOUBLE_TAP_MS) return;
      if (paneHistory.back(hashOf({}, filters))) {
        wentBackAt.current = Date.now();
        return;
      }
      goal.current = { pane: "list", ...opened.current };
    }
    setRoute({});
  }

  useEffect(() => {
    function handleHashChange() {
      if (!isStateHash(window.location.hash)) {
        // A plain anchor is not console state. Put the state back in the URL so
        // a reload keeps the selected task.
        if (stateHash.current) paneHistory.replace(stateHash.current);
        return;
      }
      const before = live.current;
      const parsed = parseHash(window.location.hash);
      const next: Route = { task: parsed.task ?? (before.wide ? before.route.task : undefined), view: parsed.view };
      setFilters(filtersOf(parsed));
      setRoute(next);
      if (before.wide) return;
      const target = before.paneOf(next);
      if (target === "list" && before.pane !== "list") goal.current = { pane: "list", ...opened.current };
      else if (target !== before.pane || next.task !== before.route.task) goal.current = { pane: target };
    }
    window.addEventListener("hashchange", handleHashChange);
    return () => window.removeEventListener("hashchange", handleHashChange);
  }, []);

  useEffect(() => {
    const next = hashOf(route, filters);
    stateHash.current = next;
    // Keeps history.state, and with it the marker that Back needs.
    if (window.location.hash !== next && (next || isStateHash(window.location.hash))) paneHistory.replace(next);
  }, [route, filters]);

  useLayoutEffect(() => {
    const target = goal.current;
    if (!target || target.pane !== pane) return;
    goal.current = undefined;
    scrollPage(target.top ?? 0);
    if (target.row && focusRow.current(target.row)) return;
    document.getElementById(HEADINGS[pane])?.focus({ preventScroll: true });
  });

  // Focus must not stay in a pane that a resize or a mode change has hidden.
  const layout = useRef({ wide, pane });
  useLayoutEffect(() => {
    const before = layout.current;
    layout.current = { wide, pane };
    const focused = document.activeElement;
    const formGone = before.pane === "new" && pane !== "new" && focused === document.body;
    if (focused?.closest("[hidden]") || formGone) document.getElementById(HEADINGS[pane])?.focus({ preventScroll: true });
  }, [wide, pane]);

  return {
    route,
    filters,
    setFilters: (next) => setFilters((current) => ({ ...current, ...next })),
    pane,
    go,
    showList,
    preselect: (id) => setRoute((current) => ({ ...current, task: id })),
    current: () => live.current,
    hrefFor: (id) => hashOf({ task: id }, filters),
  };
}
