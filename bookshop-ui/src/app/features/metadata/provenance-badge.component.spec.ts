import { TestBed } from '@angular/core/testing';
import { describe, expect, it } from 'vitest';

import { ProvenanceBadge } from './provenance-badge.component';

function render(source: string | null) {
  TestBed.resetTestingModule();
  const fixture = TestBed.createComponent(ProvenanceBadge);
  fixture.componentRef.setInput('source', source);
  fixture.detectChanges();
  const el = fixture.nativeElement as HTMLElement;
  const badge = el.querySelector<HTMLElement>('.badge');
  return {
    el,
    badge,
    text: badge?.querySelector('.text')?.textContent?.trim() ?? null,
    full: badge?.textContent?.replace(/\s+/g, ' ').trim() ?? null,
  };
}

describe('ProvenanceBadge', () => {
  it.each([
    ['EMBEDDED', 'embedded', 'From file'],
    ['MANUAL', 'manual', 'Edited'],
    ['GENERATED', 'generated', 'Generated'],
    ['PROVIDER:openlibrary', 'provider', 'From Open Library'],
    ['PROVIDER:googlebooks', 'provider', 'From Google Books'],
    ['PROVIDER:hardcover', 'provider', 'From hardcover'],
    ['SOMETHING_NEW', 'unknown', 'Unknown source'],
  ])('%s renders a readable label and an icon', (source, kind, label) => {
    const { badge, text, full } = render(source);
    expect(badge?.getAttribute('data-kind')).toBe(kind);
    expect(text).toBe(label);
    expect(full).toBe(`Source: ${label}`);
    const svg = badge?.querySelector('svg');
    expect(svg?.getAttribute('aria-hidden')).toBe('true');
    expect(svg?.querySelector('path')?.getAttribute('d')).toBeTruthy();
  });

  it('gives each kind a distinct icon shape, so meaning never rests on colour', () => {
    const shapes = ['EMBEDDED', 'MANUAL', 'GENERATED', 'PROVIDER:openlibrary', 'X'].map((s) =>
      render(s).badge?.querySelector('path')?.getAttribute('d'),
    );
    expect(new Set(shapes).size).toBe(shapes.length);
  });

  it('prefixes the label with visually hidden context for screen readers', () => {
    const { badge } = render('MANUAL');
    expect(badge?.querySelector('.sr-only')?.textContent?.trim()).toBe('Source:');
  });

  it('renders nothing for an empty group', () => {
    const { el } = render(null);
    expect(el.querySelector('.badge')).toBeNull();
    expect(el.textContent?.trim()).toBe('');
  });
});
