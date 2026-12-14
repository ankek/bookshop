import { provideHttpClient } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { beforeEach, describe, expect, it } from 'vitest';

import { AuditLogEntry, Page, Task } from '../../core/api/types';
import { AuditService } from '../../core/services/audit.service';
import { AuditListPage, dateToRfc3339, formatDetails } from './audit-list.page';

function entry(id: number, details: Record<string, unknown> = {}): AuditLogEntry {
  return {
    id,
    occurredAt: '2026-09-14T21:42:00Z',
    action: 'LOGIN_FAILURE',
    actor: 'Golden',
    remoteAddress: '192.0.2.12',
    details,
  };
}

function page(content: AuditLogEntry[], number = 0, totalPages = 1): Page<AuditLogEntry> {
  return {
    content,
    totalElements: content.length,
    totalPages,
    number,
    size: 20,
    first: number === 0,
    last: number === totalPages - 1,
    numberOfElements: content.length,
    empty: content.length === 0,
    sort: { sorted: true, unsorted: false, empty: false },
  };
}

const task: Task = {
  id: 't1',
  type: 'AUDIT_VERIFY',
  status: 'QUEUED',
  libraryId: null,
  progress: { processed: 0, total: 0, currentFile: '' },
  startedAt: '2026-09-14T21:42:00Z',
  finishedAt: null,
  error: null,
};

describe('AuditService', () => {
  let http: HttpTestingController;
  let svc: AuditService;
  beforeEach(() => {
    TestBed.resetTestingModule();
    TestBed.configureTestingModule({
      providers: [provideHttpClient(), provideHttpClientTesting()],
    });
    http = TestBed.inject(HttpTestingController);
    svc = TestBed.inject(AuditService);
  });

  it('repeats action and drops empty params', () => {
    svc
      .list({
        action: ['LOGIN_FAILURE', 'LOGOUT'],
        actor: '',
        from: '2026-01-01T00:00:00Z',
        page: 2,
      })
      .subscribe();
    const req = http.expectOne((r) => r.url === '/api/v1/audit-logs');
    expect(req.request.params.getAll('action')).toEqual(['LOGIN_FAILURE', 'LOGOUT']);
    expect(req.request.params.has('actor')).toBe(false);
    expect(req.request.params.get('from')).toBe('2026-01-01T00:00:00Z');
    expect(req.request.params.get('page')).toBe('2');
    expect(req.request.params.get('sort')).toBe('occurredAt,desc');
    req.flush(page([]));
  });

  it('POSTs verify', () => {
    svc.verify().subscribe();
    const req = http.expectOne('/api/v1/audit-logs/verify');
    expect(req.request.method).toBe('POST');
    req.flush(task, { status: 202, statusText: 'Accepted' });
  });
});

describe('helpers', () => {
  it('maps to-date to the start of the next local day (exclusive bound)', () => {
    const from = new Date(dateToRfc3339('2026-09-14', false)!);
    const to = new Date(dateToRfc3339('2026-09-14', true)!);
    expect(from.getDate()).toBe(14);
    expect(to.getDate()).toBe(15);
    expect(dateToRfc3339('', true)).toBeUndefined();
  });

  it('formats details compactly', () => {
    expect(formatDetails({ a: 'x', b: { c: 1 } })).toBe('a: x, b: {"c":1}');
    expect(formatDetails({})).toBe('');
  });
});

describe('AuditListPage', () => {
  let http: HttpTestingController;
  beforeEach(() => {
    TestBed.resetTestingModule();
    TestBed.configureTestingModule({
      providers: [provideHttpClient(), provideHttpClientTesting(), provideRouter([])],
    });
    http = TestBed.inject(HttpTestingController);
  });

  const listReq = () => http.expectOne((r) => r.url === '/api/v1/audit-logs');

  function create() {
    const fixture = TestBed.createComponent(AuditListPage);
    fixture.detectChanges();
    return fixture;
  }

  it('loads, renders details as text, filters and pages', () => {
    const fixture = create();
    listReq().flush(page([entry(1, { note: '<b>x</b>' })], 0, 2));
    fixture.detectChanges();
    const el = fixture.nativeElement as HTMLElement;
    expect(el.querySelectorAll('tbody tr').length).toBe(1);
    expect(el.querySelector('b')).toBeNull();
    expect(el.textContent).toContain('note: <b>x</b>');
    expect(el.textContent).toContain('Login failed');

    fixture.componentInstance.toggleAction('LOGOUT', true);
    fixture.componentInstance.draftActor.set(' anton ');
    fixture.componentInstance.draftFrom.set('2026-09-14');
    fixture.componentInstance.apply();
    const filtered = listReq();
    expect(filtered.request.params.getAll('action')).toEqual(['LOGOUT']);
    expect(filtered.request.params.get('actor')).toBe('anton');
    expect(filtered.request.params.get('from')).toMatch(/Z$/);
    expect(filtered.request.params.has('to')).toBe(false);
    expect(filtered.request.params.get('page')).toBe('0');
    filtered.flush(page([entry(2)], 0, 2));

    fixture.componentInstance.goToPage(1);
    const next = listReq();
    expect(next.request.params.get('page')).toBe('1');
    expect(next.request.params.get('actor')).toBe('anton');
    next.flush(page([entry(3)], 1, 2));
  });

  it('surfaces INVALID_SORT_FIELD', () => {
    const fixture = create();
    listReq().flush(
      { code: 'INVALID_SORT_FIELD', message: 'bad sort', status: 400, details: null },
      { status: 400, statusText: 'Bad Request' },
    );
    fixture.detectChanges();
    expect(
      (fixture.nativeElement as HTMLElement).querySelector('[role=alert]')?.textContent,
    ).toContain('INVALID_SORT_FIELD');
  });

  it('verify: 202 shows started notice, 409 shows non-error notice', () => {
    const fixture = create();
    listReq().flush(page([]));
    fixture.componentInstance.verify();
    http
      .expectOne('/api/v1/audit-logs/verify')
      .flush(task, { status: 202, statusText: 'Accepted' });
    fixture.detectChanges();
    const el = fixture.nativeElement as HTMLElement;
    expect(el.textContent).toContain('Verification started.');
    expect(el.querySelector('a[href="/tasks"]')).not.toBeNull();

    fixture.componentInstance.verify();
    http
      .expectOne('/api/v1/audit-logs/verify')
      .flush(
        { code: 'AUDIT_VERIFY_ALREADY_RUNNING', message: 'running', status: 409, details: null },
        { status: 409, statusText: 'Conflict' },
      );
    fixture.detectChanges();
    expect(el.textContent).toContain('already running');
    expect(el.querySelector('[role=alert]')).toBeNull();
  });
});
