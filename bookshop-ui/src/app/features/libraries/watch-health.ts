import { LibraryWatchHealth } from '../../core/api/types';

/** Literal keys (not built from the value) so the catalog-coverage spec can see them. */
const MECHANISM_KEYS: Record<string, string> = {
  OFF: 'watch.mechanism.off',
  INOTIFY: 'watch.mechanism.inotify',
  POLL: 'watch.mechanism.poll',
};

const REASON_KEYS: Record<string, string> = {
  INOTIFY_LIMIT: 'watch.reason.inotify_limit',
  UNSUPPORTED_FS: 'watch.reason.unsupported_fs',
  WATCHER_ERROR: 'watch.reason.watcher_error',
  MASS_DISAPPEARANCE: 'watch.reason.mass_disappearance',
};

export const MASS_DISAPPEARANCE = 'MASS_DISAPPEARANCE';

export function mechanismKey(watch: LibraryWatchHealth): string {
  return MECHANISM_KEYS[watch.mechanism] ?? 'watch.mechanism.poll';
}

/** Key for the fallback reason, or null when there is none; unknown codes use the generic key. */
export function reasonKey(watch: LibraryWatchHealth): string | null {
  if (!watch.fallbackReason) return null;
  return REASON_KEYS[watch.fallbackReason] ?? 'watch.reason.unknown';
}

export function isMassDisappearance(watch: LibraryWatchHealth | undefined): boolean {
  return watch?.fallbackReason === MASS_DISAPPEARANCE;
}
