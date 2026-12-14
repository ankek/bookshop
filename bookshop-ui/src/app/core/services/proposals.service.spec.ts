import { TestBed } from '@angular/core/testing';
import { Observable, of, throwError } from 'rxjs';
import { Mock, beforeEach, describe, expect, it, vi } from 'vitest';

import { Api, ApiError } from '../api/api';
import { ProposalApplyResponse } from '../api/metadata.types';
import { MetadataError } from './metadata.service';
import { ProposalsService } from './proposals.service';

describe('ProposalsService', () => {
  let get: Mock<(path: string, params?: Record<string, unknown>) => Observable<unknown>>;
  let post: Mock<(path: string, body?: unknown) => Observable<unknown>>;
  let service: ProposalsService;

  beforeEach(() => {
    get = vi.fn(() => of({}));
    post = vi.fn(() => of({}));
    TestBed.resetTestingModule();
    TestBed.configureTestingModule({ providers: [{ provide: Api, useValue: { get, post } }] });
    service = TestBed.inject(ProposalsService);
  });

  it('startRefresh POSTs the request as-is', () => {
    const body = { libraryId: 3, mode: 'FILL_GAPS' as const, review: false };
    service.startRefresh(body).subscribe();
    expect(post).toHaveBeenCalledWith('/metadata/refresh', body);
  });

  it('startRefresh surfaces 409 as an ApiError with its code', () => {
    post.mockReturnValue(
      throwError(() => new ApiError('METADATA_REFRESH_ALREADY_RUNNING', 'busy', 409)),
    );
    let caught: unknown;
    service
      .startRefresh({ libraryId: 1, mode: 'OVERWRITE' })
      .subscribe({ error: (e) => (caught = e) });
    expect(caught).toBeInstanceOf(MetadataError);
    expect((caught as ApiError).code).toBe('METADATA_REFRESH_ALREADY_RUNNING');
    expect((caught as ApiError).status).toBe(409);
  });

  it('refreshSummary GETs the task summary', () => {
    service.refreshSummary('t-1').subscribe();
    expect(get).toHaveBeenCalledWith('/metadata/refresh/t-1/summary');
  });

  it('list sends filters and a sort as "field,direction"', () => {
    service
      .list({ libraryId: 2, taskId: 't', minScore: 60, maxScore: 90, sort: 'matchScore', page: 1 })
      .subscribe();
    expect(get).toHaveBeenCalledWith('/metadata/proposals', {
      libraryId: 2,
      taskId: 't',
      minScore: 60,
      maxScore: 90,
      page: 1,
      sort: 'matchScore,desc',
    });
    service.list({ sort: 'title', direction: 'asc' }).subscribe();
    expect(get).toHaveBeenLastCalledWith('/metadata/proposals', { sort: 'title,asc' });
    service.list().subscribe();
    expect(get).toHaveBeenLastCalledWith('/metadata/proposals', {});
  });

  it('get maps 404 PROPOSAL_NOT_FOUND to an ApiError', () => {
    get.mockReturnValue(throwError(() => new ApiError('PROPOSAL_NOT_FOUND', 'gone', 404)));
    let caught: unknown;
    service.get('p1').subscribe({ error: (e) => (caught = e) });
    expect(get).toHaveBeenCalledWith('/metadata/proposals/p1');
    expect((caught as ApiError).code).toBe('PROPOSAL_NOT_FOUND');
  });

  it('apply and reject POST their bodies', () => {
    service.apply({ items: [{ id: 'a', fields: ['title'] }] }).subscribe();
    expect(post).toHaveBeenCalledWith('/metadata/proposals/apply', {
      items: [{ id: 'a', fields: ['title'] }],
    });
    service.reject({ ids: ['a'] }).subscribe();
    expect(post).toHaveBeenCalledWith('/metadata/proposals/reject', { ids: ['a'] });
    service.reject({ all: true, maxScore: 50 }).subscribe();
    expect(post).toHaveBeenLastCalledWith('/metadata/proposals/reject', {
      all: true,
      maxScore: 50,
    });
  });

  const round = (id: string, remaining: number): ProposalApplyResponse => ({
    results: [{ id, bookId: 1, applied: ['title'], skipped: [] }],
    remaining,
  });

  it('applyAll repeats until remaining is 0 and merges the results', () => {
    post
      .mockReturnValueOnce(of(round('a', 700)))
      .mockReturnValueOnce(of(round('b', 200)))
      .mockReturnValueOnce(of(round('c', 0)));
    let out: ProposalApplyResponse | undefined;
    service.applyAll(80, 4).subscribe((r) => (out = r));
    expect(post).toHaveBeenCalledTimes(3);
    expect(post).toHaveBeenCalledWith('/metadata/proposals/apply', {
      all: true,
      minScore: 80,
      libraryId: 4,
    });
    expect(out?.remaining).toBe(0);
    expect(out?.results.map((r) => r.id)).toEqual(['a', 'b', 'c']);
  });

  it('applyAll stops when a round makes no progress', () => {
    post.mockReturnValue(of(round('a', 5)));
    let out: ProposalApplyResponse | undefined;
    service.applyAll(80).subscribe((r) => (out = r));
    expect(post).toHaveBeenCalledTimes(2);
    expect(out?.remaining).toBe(5);
  });
});
