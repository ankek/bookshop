import { ChangeDetectionStrategy, Component, computed, inject, input } from '@angular/core';

import { ProvenanceKind, parseProvenance } from '../../core/api/metadata.types';
import { I18nService } from '../../core/i18n/i18n.service';

/** Literal keys so the catalog-coverage spec can see them. */
const KIND_KEYS: Record<Exclude<ProvenanceKind, 'provider'>, string> = {
  embedded: 'metadata.source.embedded',
  manual: 'metadata.source.manual',
  generated: 'metadata.source.generated',
  unknown: 'metadata.source.unknown',
};

/** Display names for the known providers; an unknown id is shown as-is. */
const PROVIDER_KEYS: Record<string, string> = {
  openlibrary: 'metadata.provider.openlibrary',
  googlebooks: 'metadata.provider.googlebooks',
};

/** SVG path data per kind (16x16, stroked). Each kind has a distinct shape. */
const ICONS: Record<ProvenanceKind, string> = {
  // a page with a folded corner: read from the file
  embedded: 'M4 1.5h5.5L12.5 4.5v10h-8.5zM9.5 1.5v3h3',
  // a pencil: edited by hand
  manual: 'M3 13l.6-2.6L10.8 3.2l2 2-7.2 7.2zM9.6 4.4l2 2',
  // a four-point spark: generated
  generated: 'M8 1.5l1.6 4.9L14.5 8l-4.9 1.6L8 14.5l-1.6-4.9L1.5 8l4.9-1.6z',
  // a globe: fetched from an online provider
  provider:
    'M8 1.5a6.5 6.5 0 1 0 0 13a6.5 6.5 0 1 0 0-13zM1.5 8h13M8 1.5c2.2 2.4 2.2 10.6 0 13M8 1.5c-2.2 2.4-2.2 10.6 0 13',
  // a circle with a question mark
  unknown:
    'M8 1.5a6.5 6.5 0 1 0 0 13a6.5 6.5 0 1 0 0-13zM6.2 6.2a1.8 1.8 0 1 1 2.6 1.6c-.6.3-.8.7-.8 1.3M8 11.2v.1',
};

/**
 * Says where a field's value came from: an icon plus a readable label
 * ("From file", "Edited", "Generated", "From Open Library").
 *
 * Meaning is carried by the text and the icon shape; the tint is decoration
 * only (NFR-06: never colour alone). A visually hidden "Source:" prefix gives
 * screen readers context, since the badge sits beside a field. An empty group
 * (`null`) renders nothing.
 */
@Component({
  selector: 'app-provenance-badge',
  changeDetection: ChangeDetectionStrategy.OnPush,
  template: `
    @if (provenance(); as p) {
      <span class="badge" [attr.data-kind]="p.kind" [attr.title]="text()">
        <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true" focusable="false">
          <path [attr.d]="icon()" />
        </svg>
        <span class="sr-only">{{ prefix() }} </span>
        <span class="text">{{ text() }}</span>
      </span>
    }
  `,
  styles: `
    :host {
      display: inline-flex;
    }

    .badge {
      display: inline-flex;
      align-items: center;
      gap: 4px;
      padding: 2px 8px;
      border: 1px solid var(--border);
      border-radius: 999px;
      background: var(--surface-sunken);
      color: var(--ink-muted);
      font-size: 12px;
      line-height: 18px;
      white-space: nowrap;
    }

    .badge[data-kind='manual'] {
      border-color: color-mix(in srgb, var(--accent) 35%, var(--border));
      background: var(--accent-soft);
      color: var(--ink);
    }

    .badge[data-kind='provider'] {
      background: var(--surface);
      color: var(--ink);
    }

    svg {
      flex: none;
      fill: none;
      stroke: currentColor;
      stroke-width: 1.4;
      stroke-linecap: round;
      stroke-linejoin: round;
    }
  `,
})
export class ProvenanceBadge {
  /** A `fieldSources` value: `EMBEDDED`, `MANUAL`, `GENERATED`, `PROVIDER:<id>`, or null. */
  readonly source = input<string | null | undefined>(null);

  private readonly i18n = inject(I18nService);

  readonly provenance = computed(() => parseProvenance(this.source()));
  readonly icon = computed(() => ICONS[this.provenance()?.kind ?? 'unknown']);
  readonly prefix = computed(() => this.i18n.t('metadata.source.label'));
  readonly text = computed(() => {
    const p = this.provenance();
    if (!p) return '';
    if (p.kind !== 'provider') return this.i18n.t(KIND_KEYS[p.kind]);
    const id = p.providerId ?? '';
    const name = PROVIDER_KEYS[id] ? this.i18n.t(PROVIDER_KEYS[id]) : id;
    return this.i18n.t('metadata.source.provider', { provider: name });
  });
}
