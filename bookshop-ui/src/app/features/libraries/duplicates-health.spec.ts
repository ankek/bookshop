import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { describe, expect, it } from 'vitest';

import type { DuplicateHealth } from '../../core/api/duplicates.types';
import { AuthService } from '../../core/auth/auth.service';
import { DuplicatesHealthComponent } from './duplicates-health.component';

function make(duplicates: DuplicateHealth | null, canManage = true) {
  TestBed.resetTestingModule();
  TestBed.configureTestingModule({
    providers: [provideRouter([]), { provide: AuthService, useValue: { can: () => canManage } }],
  });
  const f = TestBed.createComponent(DuplicatesHealthComponent);
  f.componentRef.setInput('duplicates', duplicates);
  f.componentRef.setInput('libraryId', 7);
  f.componentRef.setInput('libraryName', 'Main');
  f.detectChanges();
  return f;
}

const health = (candidateGroups: number, hiddenBooks = 0): DuplicateHealth => ({
  candidateGroups,
  candidateBooks: candidateGroups * 2,
  hiddenBooks,
});
const el = (f: ReturnType<typeof make>) => f.nativeElement as HTMLElement;

describe('DuplicatesHealthComponent', () => {
  it('shows the count and a Review link to the duplicates page', () => {
    const f = make(health(3));
    expect(el(f).textContent).toContain('3 possible duplicates');
    const link = el(f).querySelector('a') as HTMLAnchorElement;
    expect(link.getAttribute('href')).toBe('/libraries/7/duplicates');
    expect(link.textContent).toContain('Review duplicates');
    expect(link.getAttribute('aria-label')).toContain('Main');
  });

  it('uses the singular for one group', () => {
    const count = el(make(health(1))).querySelector('[data-testid="duplicates-health-count"]');
    expect(count?.textContent?.trim()).toBe('1 possible duplicate');
  });

  it('styles the Review link as primary only when asked', () => {
    const f = make(health(2));
    const link = () => el(f).querySelector('a') as HTMLAnchorElement;
    expect(link().classList.contains('btn-secondary')).toBe(true);
    f.componentRef.setInput('primary', true);
    f.detectChanges();
    expect(link().classList.contains('btn-primary')).toBe(true);
  });

  it('is hidden when there are no candidate groups', () => {
    expect(el(make(health(0, 4))).querySelector('section')).toBeNull();
    expect(el(make(null)).querySelector('section')).toBeNull();
  });

  it('is hidden for non-managers', () => {
    expect(el(make(health(3), false)).querySelector('section')).toBeNull();
  });

  it('updates when a health frame replaces the input', () => {
    const f = make(health(0));
    expect(el(f).querySelector('section')).toBeNull();
    f.componentRef.setInput('duplicates', health(5, 2));
    f.detectChanges();
    expect(el(f).textContent).toContain('5 possible duplicates');
    expect(el(f).textContent).toContain('2 hidden copies');
  });
});
