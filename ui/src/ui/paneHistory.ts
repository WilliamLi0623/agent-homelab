// The history marker that tells a tap in the list from a deep link, so the
// page's own Back never leaves the site.
interface PaneState { fromList?: boolean }

// An empty URL would leave the present hash in place.
function urlFor(hash: string): string {
  return hash || `${window.location.pathname}${window.location.search}`;
}

export const paneHistory = {
  open(hash: string): void {
    window.history.pushState({ fromList: true } satisfies PaneState, "", urlFor(hash));
  },
  // Keeps the state object, and with it the marker.
  replace(hash: string): void {
    window.history.replaceState(window.history.state, "", urlFor(hash));
  },
  // True: the browser goes back and fires popstate/hashchange. False: the list
  // hash replaced the deep link, no event fires, and the caller updates itself.
  back(listHash: string): boolean {
    if ((window.history.state as PaneState | null)?.fromList) {
      window.history.back();
      return true;
    }
    window.history.replaceState(null, "", urlFor(listHash));
    return false;
  },
};
