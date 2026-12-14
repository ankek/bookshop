import { Injectable, inject } from '@angular/core';
import { Observable } from 'rxjs';

import { Api } from '../api/api';
import { AuditLogEntry, AuditQuery, Page, Task } from '../api/types';

/** Admin-only audit log API (T065). */
@Injectable({ providedIn: 'root' })
export class AuditService {
  private readonly api = inject(Api);

  /** `action` repeats as `action=A&action=B`; empty values are dropped by Api. */
  list(query: AuditQuery = {}): Observable<Page<AuditLogEntry>> {
    return this.api.get<Page<AuditLogEntry>>('/audit-logs', {
      sort: 'occurredAt,desc',
      ...query,
    });
  }

  /** 202 with an AUDIT_VERIFY task; 409 AUDIT_VERIFY_ALREADY_RUNNING when one is in flight. */
  verify(): Observable<Task> {
    return this.api.post<Task>('/audit-logs/verify');
  }
}
