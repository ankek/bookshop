import { TestBed } from '@angular/core/testing';
import { describe, expect, it } from 'vitest';

import { METADATA_GROUPS, MetadataGroup } from '../../core/api/metadata.types';
import { EN } from '../../core/i18n/locales/en';
import { FIELD_LABEL_KEYS, LockToggle } from './lock-toggle.component';

function setup(field: MetadataGroup, locked = false, extra: Record<string, unknown> = {}) {
  TestBed.resetTestingModule();
  const fixture = TestBed.createComponent(LockToggle);
  fixture.componentRef.setInput('field', field);
  fixture.componentRef.setInput('locked', locked);
  for (const [k, v] of Object.entries(extra)) fixture.componentRef.setInput(k, v);
  fixture.detectChanges();
  const el = fixture.nativeElement as HTMLElement;
  const button = () => el.querySelector<HTMLButtonElement>('button')!;
  return { fixture, el, button, component: fixture.componentInstance };
}

describe('LockToggle', () => {
  it('is a button named "Lock <field>" with aria-pressed reflecting the state', () => {
    const { button } = setup('title', false);
    expect(button().getAttribute('type')).toBe('button');
    expect(button().getAttribute('aria-label')).toBe('Lock Title');
    expect(button().getAttribute('aria-pressed')).toBe('false');
    expect(button().getAttribute('title')).toBe('Lock Title (Unlocked)');

    const on = setup('publishedDate', true);
    expect(on.button().getAttribute('aria-label')).toBe('Lock Published date');
    expect(on.button().getAttribute('aria-pressed')).toBe('true');
    expect(on.button().getAttribute('title')).toBe('Lock Published date (Locked)');
  });

  it('keeps the accessible name stable and changes the icon shape, not just colour', () => {
    const { button, fixture } = setup('isbn', false);
    expect(button().querySelector('[data-shackle="open"]')).not.toBeNull();
    button().click();
    fixture.detectChanges();
    expect(button().getAttribute('aria-label')).toBe('Lock ISBN');
    expect(button().getAttribute('aria-pressed')).toBe('true');
    expect(button().querySelector('[data-shackle="closed"]')).not.toBeNull();
    expect(button().querySelector('svg')?.getAttribute('aria-hidden')).toBe('true');
  });

  it('toggles on click and emits lockedChange each time', () => {
    const { button, fixture, component } = setup('series', false);
    const emitted: boolean[] = [];
    component.locked.subscribe((v) => emitted.push(v));
    button().click();
    fixture.detectChanges();
    button().click();
    fixture.detectChanges();
    expect(emitted).toEqual([true, false]);
    expect(button().getAttribute('aria-pressed')).toBe('false');
  });

  it('is a native button, so Enter and Space activate it from the keyboard', () => {
    const { button } = setup('tags');
    expect(button().tagName).toBe('BUTTON');
    expect(button().tabIndex).toBe(0);
  });

  it('does nothing when disabled', () => {
    const { button, fixture, component } = setup('cover', true, { disabled: true });
    expect(button().disabled).toBe(true);
    component.toggle();
    fixture.detectChanges();
    expect(button().getAttribute('aria-pressed')).toBe('true');
  });

  it('uses an explicit label when given', () => {
    const { button } = setup('isbn', false, { label: 'ISBN-13' });
    expect(button().getAttribute('aria-label')).toBe('Lock ISBN-13');
  });

  it('has a catalog label for every group', () => {
    for (const group of METADATA_GROUPS) {
      expect(EN[FIELD_LABEL_KEYS[group]], group).toBeTruthy();
    }
  });
});
