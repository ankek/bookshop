import { Injectable, inject } from '@angular/core';
import { EMPTY, Observable, throwError } from 'rxjs';
import { catchError, expand, reduce } from 'rxjs/operators';

import { Api } from '../api/api';
import {
  Proposal,
  ProposalApplyRequest,
  ProposalApplyResponse,
  ProposalQuery,
  ProposalRejectRequest,
  ProposalRejectResponse,
  RefreshRequest,
  RefreshSummary,
} from '../api/metadata.types';
import { Page, Task } from '../api/types';
import { toMetadataError } from './metadata.service';

/** Upper bound on apply-all rounds; each round processes up to 500 proposals (A48, A81). */
const MAX_APPLY_ROUNDS = 200;

/**
 * Bulk refresh runs and the proposals they create (`/metadata/refresh`,
 * `/metadata/proposals`). Every route needs `CAN_BULK_METADATA_REFRESH`.
 * Failures are MetadataErrors (still ApiErrors).
 */
@Injectable({ providedIn: 'root' })
export class ProposalsService {
  private readonly api = inject(Api);

  /** Starts a run: 202 with the task; `409 METADATA_REFRESH_ALREADY_RUNNING` when one is active. */
  startRefresh(request: RefreshRequest): Observable<Task> {
    return this.api
      .post<Task>('/metadata/refresh', request)
      .pipe(catchError((error: unknown) => throwError(() => toMetadataError(error))));
  }

  refreshSummary(taskId: string): Observable<RefreshSummary> {
    return this.api
      .get<RefreshSummary>(`/metadata/refresh/${taskId}/summary`)
      .pipe(catchError((error: unknown) => throwError(() => toMetadataError(error))));
  }

  list(query: ProposalQuery = {}): Observable<Page<Proposal>> {
    const { sort, direction, ...rest } = query;
    const params: Record<string, unknown> = { ...rest };
    if (sort) params['sort'] = `${sort},${direction ?? 'desc'}`;
    return this.api
      .get<Page<Proposal>>('/metadata/proposals', params)
      .pipe(catchError((error: unknown) => throwError(() => toMetadataError(error))));
  }

  /** `404 PROPOSAL_NOT_FOUND` when unknown, invisible or expired (A82). */
  get(id: string): Observable<Proposal> {
    return this.api
      .get<Proposal>(`/metadata/proposals/${id}`)
      .pipe(catchError((error: unknown) => throwError(() => toMetadataError(error))));
  }

  /** One apply call. `{all}` handles at most 500 proposals; see applyAll for the loop. */
  apply(request: ProposalApplyRequest): Observable<ProposalApplyResponse> {
    return this.api
      .post<ProposalApplyResponse>('/metadata/proposals/apply', request)
      .pipe(catchError((error: unknown) => throwError(() => toMetadataError(error))));
  }

  /**
   * Applies every proposal at or above `minScore`, repeating until the server
   * reports `remaining: 0`. Emits once with the merged results. Stops early
   * when a round makes no progress (remaining did not shrink) so it cannot spin.
   */
  applyAll(minScore: number, libraryId?: number): Observable<ProposalApplyResponse> {
    const request: ProposalApplyRequest =
      libraryId === undefined ? { all: true, minScore } : { all: true, minScore, libraryId };
    let rounds = 0;
    let previous = Number.POSITIVE_INFINITY;
    return this.apply(request).pipe(
      expand((res) => {
        rounds += 1;
        const stalled = res.remaining >= previous;
        previous = res.remaining;
        return res.remaining > 0 && !stalled && rounds < MAX_APPLY_ROUNDS
          ? this.apply(request)
          : EMPTY;
      }),
      reduce<ProposalApplyResponse, ProposalApplyResponse>(
        (acc, res) => ({ results: [...acc.results, ...res.results], remaining: res.remaining }),
        { results: [], remaining: 0 },
      ),
    );
  }

  /** `404 PROPOSAL_NOT_FOUND` for any unknown id rejects nothing. */
  reject(request: ProposalRejectRequest): Observable<ProposalRejectResponse> {
    return this.api
      .post<ProposalRejectResponse>('/metadata/proposals/reject', request)
      .pipe(catchError((error: unknown) => throwError(() => toMetadataError(error))));
  }
}
