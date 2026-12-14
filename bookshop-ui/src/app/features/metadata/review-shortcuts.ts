export type ReviewAction = 'next' | 'prev' | 'approve' | 'reject' | 'toggle' | 'help';

/** Each shortcut with its visible hint (the page shows these next to the button equivalents). */
export const REVIEW_SHORTCUTS: readonly {
  key: string;
  label: string;
  action: ReviewAction;
}[] = [
  { key: 'j', label: 'metadata.review.key.next', action: 'next' },
  { key: 'k', label: 'metadata.review.key.prev', action: 'prev' },
  { key: 'a', label: 'metadata.review.key.approve', action: 'approve' },
  { key: 'r', label: 'metadata.review.key.reject', action: 'reject' },
  { key: 'Space', label: 'metadata.review.key.toggle', action: 'toggle' },
  { key: '?', label: 'metadata.review.key.help', action: 'help' },
];

/** True when typing is going on, so single-key shortcuts must stay out of the way. */
export function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (target.isContentEditable) return true;
  const tag = target.tagName;
  return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT';
}

/**
 * Maps a key event to a review action, or null when it is not ours: modified
 * keys, typing in a field, or Space on a focused button/link (which would
 * otherwise act twice: native click plus the shortcut).
 */
export function actionForKey(event: KeyboardEvent): ReviewAction | null {
  if (event.ctrlKey || event.metaKey || event.altKey) return null;
  if (isEditableTarget(event.target)) return null;
  switch (event.key) {
    case 'j':
      return 'next';
    case 'k':
      return 'prev';
    case 'a':
      return 'approve';
    case 'r':
      return 'reject';
    case '?':
      return 'help';
    case ' ': {
      const target = event.target;
      if (
        target instanceof HTMLElement &&
        (target.tagName === 'BUTTON' || target.tagName === 'A')
      ) {
        return null;
      }
      return 'toggle';
    }
    default:
      return null;
  }
}
