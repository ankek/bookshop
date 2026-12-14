import { Injectable, inject } from '@angular/core';
import { Observable } from 'rxjs';

import { Api } from '../api/api';
import { Author, Book, BookQuery, Page, Series } from '../api/types';

@Injectable({ providedIn: 'root' })
export class CatalogService {
  private readonly api = inject(Api);

  authors(page = 0, size = 100): Observable<Page<Author>> {
    return this.api.get<Page<Author>>('/authors', { page, size });
  }

  author(id: number): Observable<Author> {
    return this.api.get<Author>(`/authors/${id}`);
  }

  authorBooks(id: number, query: BookQuery = {}): Observable<Page<Book>> {
    return this.api.get<Page<Book>>(`/authors/${id}/books`, query as Record<string, unknown>);
  }

  series(page = 0, size = 100): Observable<Page<Series>> {
    return this.api.get<Page<Series>>('/series', { page, size });
  }

  /** A series is addressed by its URL-encoded name (§12.7). */
  seriesBooks(name: string, query: BookQuery = {}): Observable<Page<Book>> {
    return this.api.get<Page<Book>>(
      `/series/${encodeURIComponent(name)}/books`,
      query as Record<string, unknown>,
    );
  }

  /** Typeahead: books directly, no page envelope, bounded by limit (§7.5). */
  search(q: string, limit = 10): Observable<Book[]> {
    return this.api.get<Book[]>('/search', { q, limit });
  }
}
