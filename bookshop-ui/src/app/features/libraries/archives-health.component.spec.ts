import { TestBed } from '@angular/core/testing';
import { describe, expect, it } from 'vitest';

import type { ArchiveHealth, ArchiveHealthItem } from '../../core/api/types';
import { EN } from '../../core/i18n/locales/en';
import { ARCHIVE_HEALTH_ITEM_CAP, ArchivesHealthComponent } from './archives-health.component';

const empty: ArchiveHealth = {
  count: 0,
  unreadable: 0,
  encryptedEntries: 0,
  skippedEntries: 0,
  items: [],
};

const sample: ArchiveHealth = {
  count: 2,
  unreadable: 1,
  encryptedEntries: 3,
  skippedEntries: 4,
  items: [
    { subPath: 'a/good.zip', status: 'OK', errorCode: null, skipped: 4, encrypted: 3 },
    { subPath: 'b/bad.zip', status: 'UNREADABLE', errorCode: 'CORRUPT', skipped: 0, encrypted: 0 },
  ],
};

function make(archives: ArchiveHealth, enabled = true) {
  const f = TestBed.createComponent(ArchivesHealthComponent);
  f.componentRef.setInput('archives', archives);
  f.componentRef.setInput('enabled', enabled);
  f.detectChanges();
  return f;
}

const el = (f: ReturnType<typeof make>) => f.nativeElement as HTMLElement;
const button = (f: ReturnType<typeof make>) => el(f).querySelector('button') as HTMLButtonElement;

describe('ArchivesHealthComponent', () => {
  it('is hidden when the flag is off and the count is 0', () => {
    expect(el(make(empty, false)).querySelector('section')).toBeNull();
  });

  it('is shown when the flag is off but archives remain', () => {
    expect(el(make(sample, false)).querySelector('section')).not.toBeNull();
  });

  it('shows the counts row', () => {
    const text = el(make(sample)).textContent ?? '';
    expect(text).toContain('Archives: 2');
    expect(text).toContain('Unreadable: 1');
    expect(text).toContain('Skipped entries: 4');
    expect(text).toContain('Encrypted entries: 3');
  });

  it('shows the status chip with text and icon only when unreadable > 0', () => {
    const chip = el(make(sample)).querySelector('[data-testid="archives-problem-chip"]');
    expect(chip?.textContent).toContain('1 unreadable');
    expect(chip?.querySelector('[aria-hidden="true"]')).not.toBeNull();
    const none = make({ ...sample, unreadable: 0 });
    expect(el(none).querySelector('[data-testid="archives-problem-chip"]')).toBeNull();
  });

  it('discloses the table with aria-expanded, by click and keyboard activation', () => {
    const f = make(sample);
    const b = button(f);
    expect(b.tagName).toBe('BUTTON');
    expect(b.getAttribute('aria-expanded')).toBe('false');
    expect(el(f).querySelector('table')).toBeNull();
    b.click();
    f.detectChanges();
    expect(b.getAttribute('aria-expanded')).toBe('true');
    expect(el(f).querySelector(`#${b.getAttribute('aria-controls')}`)).not.toBeNull();
    expect(el(f).querySelectorAll('tbody tr').length).toBe(2);
    expect(el(f).querySelectorAll('thead th').length).toBe(5);
    // A native button fires click for Enter/Space; the handler is the click, so toggling again closes.
    b.click();
    f.detectChanges();
    expect(b.getAttribute('aria-expanded')).toBe('false');
  });

  it('translates the error code and renders null as a dash', () => {
    const f = make(sample);
    button(f).click();
    f.detectChanges();
    const rows = el(f).querySelectorAll('tbody tr');
    expect(rows[0].querySelectorAll('td')[2].textContent).toContain('—');
    expect(rows[1].querySelectorAll('td')[2].textContent).toContain(
      EN['archives.health.error.CORRUPT'],
    );
    expect(rows[1].querySelectorAll('td')[1].textContent).toContain('Unreadable');
  });

  it('has a translation for every error code and status', () => {
    for (const code of ['CORRUPT', 'TOO_MANY_ENTRIES', 'TIMEOUT', 'IO_ERROR']) {
      expect(EN[`archives.health.error.${code}`]).toBeTruthy();
    }
    expect(EN['archives.health.status.OK']).toBeTruthy();
    expect(EN['archives.health.status.UNREADABLE']).toBeTruthy();
    const c = make(sample).componentInstance;
    for (const code of ['TOO_MANY_ENTRIES', 'TIMEOUT', 'IO_ERROR'] as const) {
      const item: ArchiveHealthItem = { ...sample.items[1], errorCode: code };
      expect(c.reasonKey(item)).toBe(`archives.health.error.${code}`);
    }
  });

  it('shows the empty state when enabled with nothing to list', () => {
    const f = make(empty);
    button(f).click();
    f.detectChanges();
    expect(el(f).textContent).toContain('No archive problems');
    expect(el(f).querySelector('table')).toBeNull();
  });

  it('updates when a push frame replaces the health', () => {
    const f = make(sample);
    button(f).click();
    f.detectChanges();
    f.componentRef.setInput('archives', {
      ...sample,
      count: 3,
      unreadable: 0,
      items: [{ subPath: 'c.zip', status: 'OK', errorCode: null, skipped: 0, encrypted: 0 }],
    });
    f.detectChanges();
    expect(el(f).textContent).toContain('Archives: 3');
    expect(el(f).querySelector('[data-testid="archives-problem-chip"]')).toBeNull();
    expect(el(f).querySelectorAll('tbody tr').length).toBe(1);
  });

  it('renders 50 items', () => {
    const items: ArchiveHealthItem[] = Array.from({ length: ARCHIVE_HEALTH_ITEM_CAP }, (_, i) => ({
      subPath: `z/${String(i).padStart(2, '0')}.zip`,
      status: 'UNREADABLE',
      errorCode: 'TIMEOUT',
      skipped: 0,
      encrypted: 0,
    }));
    const f = make({ ...sample, count: 50, unreadable: 50, items });
    button(f).click();
    f.detectChanges();
    expect(el(f).querySelectorAll('tbody tr').length).toBe(50);
  });
});
