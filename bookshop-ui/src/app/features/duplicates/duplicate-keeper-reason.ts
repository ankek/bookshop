import type { DuplicateGroup } from '../../core/api/duplicates.types';

/** A rule that sets the suggested keeper apart from every other copy. */
export type KeeperReason = 'noDrm' | 'looseFile' | 'largestFile';

/**
 * Why the suggested keeper was suggested, derived only from attributes the
 * wire data carries, in the rule order: no DRM, loose file over archive entry,
 * larger file. A reason is returned only when it really distinguishes the
 * suggested copy from the others (a tie or a worse value yields nothing).
 * An empty result means "the library's format order and metadata decided".
 */
export function keeperReasons(group: DuplicateGroup): KeeperReason[] {
  const keeper = group.members.find((m) => m.bookId === group.suggestedKeeperId);
  const others = group.members.filter((m) => m.bookId !== group.suggestedKeeperId);
  if (!keeper || others.length === 0) return [];

  const reasons: KeeperReason[] = [];
  if (!keeper.drm && others.some((m) => m.drm)) reasons.push('noDrm');
  if (!keeper.inArchive && others.some((m) => m.inArchive)) reasons.push('looseFile');
  if (
    others.every((m) => keeper.sizeBytes >= m.sizeBytes) &&
    others.some((m) => keeper.sizeBytes > m.sizeBytes)
  ) {
    reasons.push('largestFile');
  }
  return reasons;
}
