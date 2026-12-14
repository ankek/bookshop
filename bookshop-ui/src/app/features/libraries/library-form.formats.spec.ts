import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { Observable, of } from 'rxjs';
import { beforeEach, describe, expect, it } from 'vitest';

import { CreateLibraryRequest, FileType, Library } from '../../core/api/types';
import { EN } from '../../core/i18n/locales/en';
import { LibrariesService } from '../../core/services/libraries.service';
import { LIBRARY_FORMATS, LibraryFormPage } from './library-form.page';

const saved: Library = {
  id: 7,
  name: 'Fiction',
  paths: [{ id: 1, path: 'fiction' }],
  organizationMode: 'AUTO_DETECT',
  allowedFormats: ['PDF', 'EPUB'],
  formatPriority: ['PDF', 'EPUB'],
  watch: false,
  watchMode: 'AUTO',
  pollIntervalSeconds: 60,
  fileNamingPattern: null,
  scanArchives: false,
  bookCount: 0,
  createdAt: '2026-01-01T00:00:00Z',
};

class Stub {
  sent: CreateLibraryRequest[] = [];
  get(): Observable<Library> {
    return of(structuredClone(saved));
  }
  update(_id: number, body: CreateLibraryRequest): Observable<Library> {
    this.sent.push(body);
    return of(saved);
  }
  create(body: CreateLibraryRequest): Observable<Library> {
    this.sent.push(body);
    return of(saved);
  }
  health(): Observable<never> {
    return new Observable();
  }
  healthEvents(): Observable<never> {
    return new Observable();
  }
}

describe('library form formats', () => {
  let stub: Stub;
  beforeEach(() => {
    stub = new Stub();
    TestBed.configureTestingModule({
      providers: [provideRouter([]), { provide: LibrariesService, useValue: stub }],
    });
  });

  function make(id?: string) {
    const f = TestBed.createComponent(LibraryFormPage);
    if (id) f.componentRef.setInput('id', id);
    f.detectChanges();
    return f;
  }

  it('offers FB2, MOBI and AZW3 with labels', () => {
    for (const f of ['FB2', 'MOBI', 'AZW3'] as FileType[]) {
      expect(LIBRARY_FORMATS).toContain(f);
      expect(EN[`formats.label.${f}`]).toBeTruthy();
    }
    for (const f of LIBRARY_FORMATS) expect(EN[`formats.label.${f}`]).toBeTruthy();
  });

  it('keeps a saved format order untouched on load', () => {
    const c = make('7').componentInstance;
    expect(c.allowed()).toEqual(['PDF', 'EPUB']);
    expect(c.priority()).toEqual(['PDF', 'EPUB']);
  });

  it('appends a newly enabled format to the priority and drops a disabled one', () => {
    const c = make('7').componentInstance;
    c.toggleFormat('FB2', true);
    expect(c.priority()).toEqual(['PDF', 'EPUB', 'FB2']);
    c.toggleFormat('PDF', false);
    expect(c.allowed()).toEqual(['EPUB', 'FB2']);
    expect(c.priority()).toEqual(['EPUB', 'FB2']);
  });

  it('defaults new libraries to the original three formats', () => {
    const c = make().componentInstance;
    expect(c.allowed()).toEqual(['EPUB', 'PDF', 'CBX']);
    expect(c.priority()).toEqual(['EPUB', 'PDF', 'CBX']);
  });
});
