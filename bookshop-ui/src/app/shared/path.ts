/**
 * The API stores and returns library paths relative to the content root, so
 * changing the mount point does not rewrite every row. `.` is that root
 * itself, which reads as nothing at all in a UI — so it is named instead.
 */
export const LIBRARY_ROOT = '.';

export function displayPath(path: string): string {
  const trimmed = path.trim();
  if (trimmed === '' || trimmed === '.' || trimmed === './') return 'Library root';
  return trimmed;
}
