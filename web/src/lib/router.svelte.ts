export const route = $state({ path: location.pathname, search: location.search });

const sync = () => {
  route.path = location.pathname;
  route.search = location.search;
};
addEventListener('popstate', sync);

export function go(to: string, replace = false) {
  if (to === route.path + route.search) return;
  history[replace ? 'replaceState' : 'pushState'](null, '', to);
  const moved = to.split('?')[0] !== route.path;
  sync();
  if (moved && !replace) scrollTo(0, 0);
}

/** Same-site links change the view without a reload. */
export function followLink(e: MouseEvent) {
  if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
  const a = (e.target as Element).closest?.('a');
  if (!a || a.target || a.hasAttribute('download') || a.origin !== location.origin) return;
  e.preventDefault();
  go(a.pathname + a.search);
}

export const param = (name: string) => new URLSearchParams(route.search).get(name) ?? '';

/** Keeps a filter in the address without adding history steps. */
export function setParam(name: string, value: string) {
  const q = new URLSearchParams(route.search);
  if (value) q.set(name, value);
  else q.delete(name);
  const s = q.toString();
  go(route.path + (s ? '?' + s : ''), true);
}
