import { signal } from '@angular/core';
import { TestBed } from '@angular/core/testing';
import { Observable, Subject } from 'rxjs';
import { beforeEach, describe, expect, it } from 'vitest';

import { adminGuard } from '../../core/auth/auth.guard';
import { PushService } from '../../core/push/push.service';
import { PushTopic } from '../../core/push/push.types';
import { routes } from '../../app.routes';
import { LOG_LINE_CAP, LogLine, LogPage } from './log.page';

const line = (n: number): LogLine => ({
  time: '2026-01-01T00:00:00Z',
  level: 'INFO',
  msg: `m${n}`,
});

describe('LogPage', () => {
  let feed: Subject<{ lines: LogLine[] }>;
  let subscribed: number;
  let unsubscribed: number;
  let topic: string;

  beforeEach(() => {
    TestBed.resetTestingModule();
    feed = new Subject();
    subscribed = 0;
    unsubscribed = 0;
    topic = '';
    TestBed.configureTestingModule({
      providers: [
        {
          provide: PushService,
          useValue: {
            connected: signal(true),
            reconnected$: new Subject<void>(),
            on: (t: string) => {
              topic = t;
              return new Observable<{ lines: LogLine[] }>((sub) => {
                subscribed++;
                const inner = feed.subscribe(sub);
                return () => {
                  unsubscribed++;
                  inner.unsubscribe();
                };
              });
            },
          },
        },
      ],
    });
  });

  it('subscribes on init and unsubscribes on destroy', () => {
    const fixture = TestBed.createComponent(LogPage);
    fixture.detectChanges();
    expect(topic).toBe(PushTopic.Log);
    expect(subscribed).toBe(1);
    fixture.destroy();
    expect(unsubscribed).toBe(1);
  });

  it('shows backlog then deltas and caps at 500, dropping the oldest', () => {
    const fixture = TestBed.createComponent(LogPage);
    fixture.detectChanges();
    feed.next({ lines: Array.from({ length: 498 }, (_, i) => line(i)) });
    feed.next({ lines: [line(498), line(499), line(500), line(501)] });
    fixture.detectChanges();
    const items = fixture.nativeElement.querySelectorAll('li.line');
    expect(items.length).toBe(LOG_LINE_CAP);
    expect(items[0].textContent).toContain('m2');
    expect(items[items.length - 1].textContent).toContain('m501');
  });

  it('keeps the list out of any aria-live region', () => {
    const fixture = TestBed.createComponent(LogPage);
    fixture.detectChanges();
    feed.next({ lines: [line(1)] });
    fixture.detectChanges();
    const list = fixture.nativeElement.querySelector('ol.lines') as HTMLElement;
    expect(list.closest('[aria-live]')).toBeNull();
    expect(list.closest('[role="status"],[role="log"]')).toBeNull();
  });

  it('shows the disconnected state when the socket is down', () => {
    TestBed.resetTestingModule();
    TestBed.configureTestingModule({
      providers: [
        {
          provide: PushService,
          useValue: {
            connected: signal(false),
            reconnected$: new Subject<void>(),
            on: () => feed,
          },
        },
      ],
    });
    const fixture = TestBed.createComponent(LogPage);
    fixture.detectChanges();
    expect(fixture.nativeElement.textContent).toContain('Disconnected');
  });
});

describe('/logs route', () => {
  it('is guarded by the admin guard', () => {
    const shell = routes.find((r) => r.path === '')!;
    const logs = shell.children!.find((r) => r.path === 'logs')!;
    expect(logs.canActivate).toContain(adminGuard);
  });
});
