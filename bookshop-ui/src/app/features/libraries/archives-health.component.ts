import { ChangeDetectionStrategy, Component, computed, input, model } from '@angular/core';

import type { ArchiveErrorCode, ArchiveHealth, ArchiveHealthItem } from '../../core/api/types';
import { TranslatePipe } from '../../core/i18n/translate.pipe';

/** The server caps `items` at this many rows (wire.md). */
export const ARCHIVE_HEALTH_ITEM_CAP = 50;

const KNOWN_CODES: readonly ArchiveErrorCode[] = [
  'CORRUPT',
  'TOO_MANY_ENTRIES',
  'TIMEOUT',
  'IO_ERROR',
];

/**
 * Archive part of a library's health: counts row, a status chip when any archive is
 * unreadable, and a disclosure holding the per-archive table (FR-048).
 *
 * The host passes `health.archives` (REST, replaced in place by `/queue/library-health`
 * frames) and the library's `scanArchives` flag. Hidden when the flag is off and the count is 0.
 */
@Component({
  selector: 'app-archives-health',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe],
  template: `
    @if (visible()) {
      <section class="stack archives-health" [attr.aria-label]="'archives.health.title' | t">
        <div class="row facts">
          <strong>{{ 'archives.health.title' | t }}</strong>
          <span class="count">{{
            'archives.health.count.archives' | t: { count: archives().count }
          }}</span>
          <span class="count">{{
            'archives.health.count.unreadable' | t: { count: archives().unreadable }
          }}</span>
          <span class="count">{{
            'archives.health.count.skipped' | t: { count: archives().skippedEntries }
          }}</span>
          <span class="count">{{
            'archives.health.count.encrypted' | t: { count: archives().encryptedEntries }
          }}</span>
          @if (archives().unreadable > 0) {
            <span class="status status-failed" data-testid="archives-problem-chip">
              <span aria-hidden="true">&#9888;</span>
              {{ 'archives.health.chip.problems' | t: { count: archives().unreadable } }}
            </span>
          }
        </div>

        <button
          type="button"
          class="btn btn-ghost btn-sm disclosure"
          [attr.aria-expanded]="open()"
          [attr.aria-controls]="panelId"
          (click)="toggle()"
        >
          {{ (open() ? 'archives.health.disclosure.hide' : 'archives.health.disclosure.show') | t }}
        </button>

        <div [id]="panelId" [hidden]="!open()">
          @if (open()) {
            @if (archives().items.length === 0) {
              <p class="muted" role="status">{{ 'archives.health.empty' | t }}</p>
            } @else {
              <div class="table-wrap">
                <table class="table">
                  <caption class="sr-only">
                    {{
                      'archives.health.table.caption' | t
                    }}
                  </caption>
                  <thead>
                    <tr>
                      <th scope="col">{{ 'archives.health.table.path' | t }}</th>
                      <th scope="col">{{ 'archives.health.table.status' | t }}</th>
                      <th scope="col">{{ 'archives.health.table.reason' | t }}</th>
                      <th scope="col">{{ 'archives.health.table.skipped' | t }}</th>
                      <th scope="col">{{ 'archives.health.table.encrypted' | t }}</th>
                    </tr>
                  </thead>
                  <tbody>
                    @for (item of archives().items; track item.subPath) {
                      <tr>
                        <td class="mono">{{ item.subPath }}</td>
                        <td>{{ statusKey(item) | t }}</td>
                        <td>
                          @if (reasonKey(item); as key) {
                            {{ key | t }}
                          } @else {
                            <span aria-label="{{ 'archives.health.error.none' | t }}">&mdash;</span>
                          }
                        </td>
                        <td>{{ item.skipped }}</td>
                        <td>{{ item.encrypted }}</td>
                      </tr>
                    }
                  </tbody>
                </table>
              </div>
              @if (archives().items.length >= cap) {
                <p class="muted">{{ 'archives.health.truncated' | t: { count: cap } }}</p>
              }
            }
          }
        </div>
      </section>
    }
  `,
  styles: `
    .facts {
      flex-wrap: wrap;
      align-items: center;
      column-gap: 14px;
      row-gap: 4px;
      font-size: 13px;
    }

    .count {
      color: var(--ink-muted);
    }

    .count + .count::before {
      margin-right: 14px;
      color: var(--border-strong);
      content: '\\00b7';
    }

    .disclosure {
      align-self: flex-start;
    }

    .table-wrap {
      overflow-x: auto;
    }

    .table {
      width: 100%;
      border-collapse: collapse;
    }

    .table th,
    .table td {
      padding: 6px 10px;
      text-align: left;
      border-bottom: 1px solid var(--border, rgba(128, 128, 128, 0.25));
      overflow-wrap: anywhere;
    }

    .sr-only {
      position: absolute;
      width: 1px;
      height: 1px;
      overflow: hidden;
      clip: rect(0 0 0 0);
      white-space: nowrap;
    }
  `,
})
export class ArchivesHealthComponent {
  private static next = 0;

  /** `LibraryHealth.archives`. */
  readonly archives = input.required<ArchiveHealth>();
  /** The library's `scanArchives` flag. */
  readonly enabled = input(false);

  /** Disclosure state; two-way so the host can open it from a next-action button. */
  readonly open = model(false);
  readonly cap = ARCHIVE_HEALTH_ITEM_CAP;
  readonly panelId = `archives-health-panel-${ArchivesHealthComponent.next++}`;

  readonly visible = computed(() => this.enabled() || this.archives().count > 0);

  toggle(): void {
    this.open.update((v) => !v);
  }

  statusKey(item: ArchiveHealthItem): string {
    return `archives.health.status.${item.status}`;
  }

  /** Translated reason key; null (rendered as a dash) for an OK archive. */
  reasonKey(item: ArchiveHealthItem): string | null {
    const code = item.errorCode;
    if (code === null) return null;
    return KNOWN_CODES.includes(code)
      ? `archives.health.error.${code}`
      : 'archives.health.error.IO_ERROR';
  }
}
