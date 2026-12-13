/**
 * The path router: the address bar is the state. `navigate` changes it,
 * `usePath` re-renders on any change (links, Back, Forward), `Link` is an
 * anchor that navigates in place. `useLeaveGuard` asks before leaving a screen
 * that holds unsaved work. The app is mounted at BASE (factory.hanzo.ai/flow):
 * paths the screens see are relative to it, addresses in the bar carry it.
 */
import { useEffect, useSyncExternalStore, type MouseEvent, type ReactNode } from 'react';

export const BASE = '/flow';

/** The path under BASE, `/` at the mount itself. */
function under(pathname: string): string {
  if (pathname === BASE) return '/';
  return pathname.startsWith(BASE + '/') ? pathname.slice(BASE.length) : pathname;
}

const listeners = new Set<() => void>();

/** The question asked before leaving the page, while a screen holds unsaved work. */
let leaving: string | null = null;

export function navigate(to: string, replace = false): void {
  if (leaving && !confirm(leaving)) return;
  if (replace) history.replaceState(null, '', BASE + to);
  else history.pushState(null, '', BASE + to);
  for (const l of listeners) l();
}

function subscribe(l: () => void): () => void {
  listeners.add(l);
  addEventListener('popstate', l);
  return () => {
    listeners.delete(l);
    removeEventListener('popstate', l);
  };
}

export function usePath(): string {
  return useSyncExternalStore(subscribe, () => under(location.pathname));
}

export function Link({ to, className, children }: { to: string; className?: string; children: ReactNode }) {
  const go = (e: MouseEvent<HTMLAnchorElement>) => {
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    navigate(to);
  };
  return (
    <a href={BASE + to} className={className} onClick={go}>
      {children}
    </a>
  );
}

/** While `when`, navigating away or closing the tab asks to confirm `message`. */
export function useLeaveGuard(when: boolean, message: string): void {
  useEffect(() => {
    if (!when) return;
    leaving = message;
    const ask = (e: BeforeUnloadEvent) => e.preventDefault();
    addEventListener('beforeunload', ask);
    return () => {
      leaving = null;
      removeEventListener('beforeunload', ask);
    };
  }, [when, message]);
}
