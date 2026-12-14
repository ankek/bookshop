import { TestBed } from '@angular/core/testing';
import { beforeEach, describe, expect, it } from 'vitest';

import { CopiesBadge } from './copies-badge.component';

function render(count: number): HTMLElement {
  const fixture = TestBed.createComponent(CopiesBadge);
  fixture.componentRef.setInput('count', count);
  fixture.detectChanges();
  return fixture.nativeElement as HTMLElement;
}

describe('CopiesBadge', () => {
  beforeEach(() => TestBed.resetTestingModule());

  it('renders nothing for zero copies', () => {
    expect(render(0).querySelector('[data-testid="copies-badge"]')).toBeNull();
  });

  it('uses the singular for one copy', () => {
    const badge = render(1).querySelector('[data-testid="copies-badge"]');
    expect(badge?.textContent?.trim()).toBe('1 other copy');
  });

  it('uses the plural for several copies and labels it for screen readers', () => {
    const badge = render(3).querySelector('[data-testid="copies-badge"]');
    expect(badge?.textContent?.trim()).toBe('3 other copies');
    expect(badge?.getAttribute('aria-label')).toContain('3');
  });
});
