import { TestBed } from '@angular/core/testing';
import { Subject, of, throwError } from 'rxjs';
import { describe, expect, it, vi } from 'vitest';

import { ApiError } from '../../core/api/api';
import { ReadStatus } from '../../core/api/types';
import { BooksService } from '../../core/services/books.service';
import { ReadStatusControl } from './read-status-control';

function setup(
  setReadStatus: (id: number, s: ReadStatus) => unknown,
  status: ReadStatus = 'UNREAD',
) {
  TestBed.resetTestingModule();
  const spy = vi.fn(setReadStatus);
  TestBed.configureTestingModule({
    providers: [{ provide: BooksService, useValue: { setReadStatus: spy } }],
  });
  const fixture = TestBed.createComponent(ReadStatusControl);
  fixture.componentRef.setInput('bookId', 7);
  fixture.componentRef.setInput('status', status);
  fixture.detectChanges();
  const el = fixture.nativeElement as HTMLElement;
  const radios = () => [...el.querySelectorAll<HTMLElement>('[role="radio"]')];
  return { fixture, el, spy, radios };
}

const ok = (_id: number, status: ReadStatus) => of({ bookId: 7, status, updatedAt: 'now' });

describe('ReadStatusControl', () => {
  it('renders a labelled radiogroup with the current option checked', () => {
    const { el, radios } = setup(ok, 'READING');
    expect(el.querySelector('[role="radiogroup"]')?.getAttribute('aria-label')).toBe(
      'Reading status',
    );
    expect(radios().map((r) => r.textContent?.trim())).toEqual(['Unread', 'Reading', 'Read']);
    expect(radios().map((r) => r.getAttribute('aria-checked'))).toEqual(['false', 'true', 'false']);
    expect(radios().map((r) => r.getAttribute('tabindex'))).toEqual(['-1', '0', '-1']);
  });

  it('clicking calls the service with the uppercase value', () => {
    const { spy, radios, fixture } = setup(ok);
    radios()[2].click();
    fixture.detectChanges();
    expect(spy).toHaveBeenCalledWith(7, 'READ');
    expect(radios()[2].getAttribute('aria-checked')).toBe('true');
  });

  it('arrow keys move the selection, wrapping around, and move focus', () => {
    const { spy, radios, fixture, el } = setup(ok, 'READ');
    document.body.appendChild(el);
    radios()[2].dispatchEvent(
      new KeyboardEvent('keydown', { key: 'ArrowRight', cancelable: true }),
    );
    fixture.detectChanges();
    expect(spy).toHaveBeenLastCalledWith(7, 'UNREAD');
    expect(radios()[0].getAttribute('aria-checked')).toBe('true');
    expect(document.activeElement).toBe(radios()[0]);

    radios()[0].dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowLeft', cancelable: true }));
    fixture.detectChanges();
    expect(spy).toHaveBeenLastCalledWith(7, 'READ');
    el.remove();
  });

  it('applies optimistically and rolls back on error, emitting the error', () => {
    const pending = new Subject<never>();
    const { fixture, radios } = setup(() => pending, 'READING');
    const failures: ApiError[] = [];
    fixture.componentInstance.failed.subscribe((e) => failures.push(e));

    radios()[2].click();
    fixture.detectChanges();
    expect(radios()[2].getAttribute('aria-checked')).toBe('true');

    const error = new ApiError('VALIDATION_FAILED', 'boom', 500, null);
    pending.error(error);
    fixture.detectChanges();

    expect(radios()[1].getAttribute('aria-checked')).toBe('true');
    expect(radios()[2].getAttribute('aria-checked')).toBe('false');
    expect(failures).toEqual([error]);
  });

  it('announces the change politely after success', () => {
    const { el, radios, fixture } = setup(ok);
    const live = el.querySelector('[data-testid="read-status-live"]')!;
    expect(live.getAttribute('aria-live')).toBe('polite');
    expect(live.textContent).toBe('');
    radios()[2].click();
    fixture.detectChanges();
    expect(live.textContent).toBe('Marked as Read');
  });
});
