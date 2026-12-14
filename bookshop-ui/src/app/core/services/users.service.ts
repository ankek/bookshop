import { Injectable, inject } from '@angular/core';
import { Observable } from 'rxjs';

import { Api } from '../api/api';
import {
  ChangePasswordRequest,
  CreateUserRequest,
  Page,
  UpdateUserRequest,
  User,
} from '../api/types';

@Injectable({ providedIn: 'root' })
export class UsersService {
  private readonly api = inject(Api);

  /**
   * Users come back in the page envelope (§4). The thin MVP's user list is
   * small enough to show at once, so one large page is requested rather than
   * paging a screen that would almost never have a second page.
   */
  list(size = 200): Observable<Page<User>> {
    return this.api.get<Page<User>>('/users', { page: 0, size, sort: 'username,asc' });
  }

  get(id: number): Observable<User> {
    return this.api.get<User>(`/users/${id}`);
  }

  /** Creation answers 204 with no body (§7.1) — the caller re-lists. */
  create(body: CreateUserRequest): Observable<void> {
    return this.api.post<void>('/users', body);
  }

  update(id: number, body: UpdateUserRequest): Observable<User> {
    return this.api.put<User>(`/users/${id}`, body);
  }

  remove(id: number): Observable<void> {
    return this.api.delete<void>(`/users/${id}`);
  }

  changePassword(id: number, body: ChangePasswordRequest): Observable<void> {
    return this.api.put<void>(`/users/${id}/password`, body);
  }
}
