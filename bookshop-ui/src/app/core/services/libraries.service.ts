import { Injectable, inject } from '@angular/core';
import { Observable } from 'rxjs';

import { PushService } from '../push/push.service';
import { PushTopic } from '../push/push.types';
import { Api } from '../api/api';
import {
  CreateLibraryRequest,
  DirectoryListing,
  Library,
  LibraryHealth,
  Task,
  UpdateLibraryRequest,
} from '../api/types';

@Injectable({ providedIn: 'root' })
export class LibrariesService {
  private readonly api = inject(Api);
  private readonly push = inject(PushService);

  list(): Observable<Library[]> {
    return this.api.get<Library[]>('/libraries');
  }

  get(id: number): Observable<Library> {
    return this.api.get<Library>(`/libraries/${id}`);
  }

  create(body: CreateLibraryRequest): Observable<Library> {
    return this.api.post<Library>('/libraries', body);
  }

  update(id: number, body: UpdateLibraryRequest): Observable<Library> {
    return this.api.put<Library>(`/libraries/${id}`, body);
  }

  remove(id: number): Observable<void> {
    return this.api.delete<void>(`/libraries/${id}`);
  }

  health(id: number): Observable<LibraryHealth> {
    return this.api.get<LibraryHealth>(`/libraries/${id}/health`);
  }

  /** Health documents pushed on /queue/library-health: the same shape GET .../health returns. */
  healthEvents(): Observable<LibraryHealth> {
    return this.push.on<LibraryHealth>(PushTopic.LibraryHealth);
  }

  /** Starts a scan. 202 with the task to poll; 409 if one is already running. */
  scan(id: number): Observable<Task> {
    return this.api.post<Task>(`/libraries/${id}/scan`);
  }

  /** Directory picker, rooted at /library and unable to escape it (§7.2). */
  browse(path?: string): Observable<DirectoryListing> {
    return this.api.get<DirectoryListing>('/filesystem/browse', { path });
  }
}
