import { TestBed } from '@angular/core/testing';
import { describe, expect, it } from 'vitest';

import { ConfidenceBadge } from './confidence-badge.component';

function render(score: number | null | undefined, describe = true) {
  TestBed.resetTestingModule();
  const fixture = TestBed.createComponent(ConfidenceBadge);
  fixture.componentRef.setInput('score', score);
  fixture.componentRef.setInput('describe', describe);
  fixture.detectChanges();
  return fixture.nativeElement as HTMLElement;
}

describe('ConfidenceBadge', () => {
  it('shows "Match NN%" with an identity-not-completeness tooltip', () => {
    const el = render(72);
    const badge = el.querySelector('[data-testid="confidence-badge"]') as HTMLElement;
    expect(badge.textContent?.trim()).toBe('Match 72%');
    expect(badge.getAttribute('title')).toContain('does not measure how complete');
    const described = badge.getAttribute('aria-describedby') as string;
    expect(el.querySelector(`#${described}`)?.textContent).toContain('identity');
  });

  it('shows nothing for a never-enriched book (null or undefined)', () => {
    expect(render(null).querySelector('[data-testid="confidence-badge"]')).toBeNull();
    expect(render(undefined).querySelector('[data-testid="confidence-badge"]')).toBeNull();
  });

  it('shows 0% (an assessed zero is not "never enriched") and rounds and clamps', () => {
    expect(render(0).textContent).toContain('Match 0%');
    expect(render(71.6).textContent).toContain('Match 72%');
    expect(render(140).textContent).toContain('Match 100%');
  });

  it('omits the tooltip when describe is off', () => {
    const badge = render(50, false).querySelector('[data-testid="confidence-badge"]');
    expect(badge?.getAttribute('title')).toBeNull();
    expect(badge?.getAttribute('aria-describedby')).toBeNull();
  });
});
