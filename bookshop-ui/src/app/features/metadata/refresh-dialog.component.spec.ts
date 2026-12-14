import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { Subject, of, throwError } from 'rxjs';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { ApiError } from '../../core/api/api';
import { Task } from '../../core/api/types';
import { AuthService } from '../../core/auth/auth.service';
import { ProposalsService } from '../../core/services/proposals.service';
import { TasksService } from '../../core/services/tasks.service';
import { RefreshDialog } from './refresh-dialog.component';

const task = (over: Partial<Task> = {}): Task => ({
  id: 'task-1',
  type: 'METADATA_REFRESH',
  status: 'RUNNING',
  libraryId: null,
  progress: { processed: 0, total: 0, currentFile: '' },
  startedAt: '2026-11-01T00:00:00Z',
  finishedAt: null,
  error: null,
  ...over,
});

const SUMMARY = {
  taskId: 'task-1',
  total: 10,
  outcomes: {
    PENDING: 0,
    APPLIED: 6,
    PROPOSED: 2,
    UNCHANGED: 1,
    SKIPPED_LOCKED: 1,
    NO_MATCH: 0,
    PROVIDER_UNAVAILABLE: 0,
    FAILED: 0,
  },
};

describe('RefreshDialog', () => {
  const startRefresh = vi.fn();
  const refreshSummary = vi.fn();
  const poll = vi.fn();
  let allowed = true;

  function setup(inputs: Record<string, unknown> = { libraryId: 3, libraryName: 'Main' }) {
    TestBed.resetTestingModule();
    startRefresh.mockReset().mockReturnValue(of(task()));
    refreshSummary.mockReset().mockReturnValue(of(SUMMARY));
    const updates = new Subject<Task>();
    poll.mockReset().mockReturnValue(updates);
    TestBed.configureTestingModule({
      providers: [
        provideRouter([]),
        { provide: AuthService, useValue: { can: () => allowed } },
        { provide: ProposalsService, useValue: { startRefresh, refreshSummary } },
        { provide: TasksService, useValue: { poll } },
      ],
    });
    const fixture = TestBed.createComponent(RefreshDialog);
    for (const [k, v] of Object.entries(inputs)) fixture.componentRef.setInput(k, v);
    document.body.appendChild(fixture.nativeElement);
    fixture.detectChanges();
    const el = fixture.nativeElement as HTMLElement;
    const q = <T extends HTMLElement>(id: string) =>
      el.querySelector<T>(`[data-testid="${id}"]`) as T;
    const settle = async () => {
      fixture.detectChanges();
      await fixture.whenStable();
      fixture.detectChanges();
    };
    const key = (target: HTMLElement, k: string, shiftKey = false) => {
      target.dispatchEvent(
        new KeyboardEvent('keydown', { key: k, shiftKey, bubbles: true, cancelable: true }),
      );
      fixture.detectChanges();
    };
    return { fixture, el, q, settle, key, updates };
  }

  beforeEach(() => {
    allowed = true;
    document.body.innerHTML = '';
  });

  async function opened(t = setup()) {
    t.q('refresh-open').click();
    await t.settle();
    return t;
  }

  it('renders nothing without CAN_BULK_METADATA_REFRESH', () => {
    allowed = false;
    const t = setup();
    expect(t.el.querySelector('[data-testid="refresh-open"]')).toBeNull();
    t.fixture.componentInstance.open();
    t.fixture.detectChanges();
    expect(t.el.querySelector('[data-testid="refresh-dialog"]')).toBeNull();
  });

  it('opens a labelled modal for the whole library', async () => {
    const t = await opened();
    const dialog = t.q('refresh-dialog');
    expect(dialog.getAttribute('role')).toBe('dialog');
    expect(dialog.getAttribute('aria-modal')).toBe('true');
    expect(dialog.getAttribute('aria-labelledby')).toBe('refresh-title');
    expect(t.q('refresh-scope').textContent).toContain('Every book in Main');
    expect(t.q('refresh-live').getAttribute('aria-live')).toBe('polite');
  });

  it('defaults review per mode until the user touches it', async () => {
    const t = await opened();
    const review = () => t.q<HTMLInputElement>('refresh-review').checked;
    expect(review()).toBe(false);
    t.q<HTMLInputElement>('mode-OVERWRITE').click();
    await t.settle();
    expect(review()).toBe(true);
    t.q<HTMLInputElement>('mode-FILL_GAPS').click();
    await t.settle();
    expect(review()).toBe(false);
    t.q<HTMLInputElement>('refresh-review').click();
    await t.settle();
    t.q<HTMLInputElement>('mode-OVERWRITE').click();
    await t.settle();
    expect(review()).toBe(true);
    t.q<HTMLInputElement>('mode-FILL_GAPS').click();
    await t.settle();
    expect(review()).toBe(true); // touched: stays
  });

  it('starts a fill-gaps run for the library without a confirmation', async () => {
    const t = await opened();
    t.q('refresh-covers').click();
    t.q('refresh-start').click();
    await t.settle();
    expect(startRefresh).toHaveBeenCalledWith({
      libraryId: 3,
      mode: 'FILL_GAPS',
      review: false,
      generateMissingCovers: true,
    });
    expect(poll).toHaveBeenCalledWith('task-1');
    expect(t.q('refresh-progress')).toBeTruthy();
    expect(t.q('refresh-task-link').getAttribute('href')).toContain('/tasks');
    expect(t.q('refresh-review-link').getAttribute('href')).toContain('/metadata/review');
  });

  it('asks for confirmation before OVERWRITE and says locked and manual fields are kept', async () => {
    const t = await opened();
    t.q<HTMLInputElement>('mode-OVERWRITE').click();
    await t.settle();
    t.q('refresh-start').click();
    await t.settle();
    expect(startRefresh).not.toHaveBeenCalled();
    expect(t.q('refresh-confirm').textContent).toContain(
      'Locked fields and fields you edited manually are kept',
    );
    t.q('refresh-confirm-back').click();
    await t.settle();
    expect(t.el.querySelector('[data-testid="refresh-confirm"]')).toBeNull();
    t.q('refresh-start').click();
    await t.settle();
    t.q('refresh-confirm-yes').click();
    await t.settle();
    expect(startRefresh).toHaveBeenCalledWith({
      libraryId: 3,
      mode: 'OVERWRITE',
      review: true,
      generateMissingCovers: false,
    });
  });

  it('uses bookIds as the scope when given', async () => {
    const t = setup({ bookIds: [4, 5, 6], libraryId: 3, showTrigger: false });
    t.fixture.componentInstance.open();
    await t.settle();
    expect(t.q('refresh-scope').textContent).toContain('3 selected books');
    t.q('refresh-start').click();
    await t.settle();
    expect(startRefresh.mock.calls[0][0]).toMatchObject({ bookIds: [4, 5, 6] });
    expect(startRefresh.mock.calls[0][0].libraryId).toBeUndefined();
  });

  it('announces progress politely and shows the summary when the task finishes', async () => {
    const t = await opened();
    t.q('refresh-start').click();
    await t.settle();
    t.updates.next(task({ progress: { processed: 4, total: 10, currentFile: '' } }));
    await t.settle();
    expect(t.q('refresh-live').textContent).toContain('4 of 10 books processed');
    expect(t.q('refresh-progress').textContent).toContain('Running');
    t.updates.next(
      task({ status: 'COMPLETED', progress: { processed: 10, total: 10, currentFile: '' } }),
    );
    await t.settle();
    expect(refreshSummary).toHaveBeenCalledWith('task-1');
    expect(t.q('refresh-live').textContent).toContain('The refresh finished');
    expect(t.q('outcome-APPLIED').textContent).toContain('Updated: 6');
    expect(t.q('outcome-PROPOSED').textContent).toContain('Proposed for review: 2');
    expect(t.el.querySelector('[data-testid="outcome-NO_MATCH"]')).toBeNull();
  });

  it('maps 409 METADATA_REFRESH_ALREADY_RUNNING to a message and stays startable', async () => {
    const t = await opened();
    startRefresh.mockReturnValue(
      throwError(() => new ApiError('METADATA_REFRESH_ALREADY_RUNNING', 'busy', 409)),
    );
    t.q('refresh-start').click();
    await t.settle();
    expect(t.q('refresh-error').textContent).toContain('already running');
    expect(t.q('refresh-error').hasAttribute('hidden')).toBe(false);
    expect(t.q<HTMLButtonElement>('refresh-start').disabled).toBe(false);
  });

  it('closes on Escape and restores focus to the trigger; traps Tab', async () => {
    const t = await opened();
    const first = t.q('refresh-dialog').querySelector<HTMLElement>('input') as HTMLElement;
    expect(document.activeElement).toBe(first);
    t.q('refresh-start').focus();
    t.key(t.q('refresh-start'), 'Tab');
    expect(document.activeElement).toBe(first);
    t.key(t.q('refresh-dialog'), 'Escape');
    await t.settle();
    expect(t.el.querySelector('[data-testid="refresh-dialog"]')).toBeNull();
    expect(document.activeElement).toBe(t.q('refresh-open'));
  });
});
