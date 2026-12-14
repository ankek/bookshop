import { ChangeDetectionStrategy, Component, computed, inject, signal } from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';

import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { PushService } from '../../core/push/push.service';
import { PushTopic } from '../../core/push/push.types';

/** Most lines kept in the browser; older lines are dropped first. */
export const LOG_LINE_CAP = 500;

/** Mirrors bookshop-api/internal/push/envelope.go LogLine. */
export interface LogLine {
  time: string;
  level: string;
  msg: string;
  attrs?: Record<string, unknown>;
}

interface LogPayload {
  lines: LogLine[];
}

/** Admin live log: the server sends a backlog snapshot, then deltas. */
@Component({
  selector: 'app-log-page',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe],
  template: `
    <header class="head">
      <h1>{{ 'logs.title' | t }}</h1>
      <button type="button" (click)="clear()">{{ 'logs.clear' | t }}</button>
    </header>

    <p class="status" role="status">
      @if (connected()) {
        {{ 'logs.live' | t: { n: cap } }}
      } @else {
        {{ 'logs.disconnected' | t }}
      }
    </p>

    @if (lines().length === 0) {
      <p class="empty">{{ 'logs.empty' | t }}</p>
    } @else {
      <ol class="lines" [attr.aria-label]="'logs.list' | t">
        @for (line of lines(); track line.id) {
          <li class="line" [attr.data-level]="line.level">
            <time class="time" [attr.datetime]="line.time">{{ line.time }}</time>
            <span class="level">{{ line.level }}</span>
            <span class="msg">{{ line.msg }}</span>
            @if (line.attrs) {
              <span class="attrs">{{ line.attrs }}</span>
            }
          </li>
        }
      </ol>
    }
  `,
  styles: `
    .head {
      display: flex;
      justify-content: space-between;
      align-items: center;
    }

    .status,
    .empty {
      color: var(--ink-muted);
    }

    .lines {
      margin: 0;
      padding: 0;
      list-style: none;
      font-family: ui-monospace, monospace;
      font-size: 12px;
    }

    .line {
      display: flex;
      flex-wrap: wrap;
      gap: 8px;
      padding: 2px 0;
      border-bottom: 1px solid var(--border);
    }

    .time,
    .attrs {
      color: var(--ink-muted);
    }

    .level {
      min-width: 5ch;
      font-weight: 600;
    }

    .line[data-level='ERROR'] .level {
      color: var(--danger, #c0392b);
    }

    .line[data-level='WARN'] .level {
      color: var(--warning);
    }
  `,
})
export class LogPage {
  private readonly push = inject(PushService);
  private nextId = 0;

  readonly cap = LOG_LINE_CAP;
  readonly connected = this.push.connected;
  private readonly store = signal<(Omit<LogLine, 'attrs'> & { id: number; attrs?: string })[]>([]);
  readonly lines = computed(() => this.store());

  constructor() {
    // Subscribing sends `subscribe` on /queue/log; teardown on destroy sends `unsubscribe`.
    this.push
      .on<LogPayload>(PushTopic.Log)
      .pipe(takeUntilDestroyed())
      .subscribe((payload) => this.append(payload?.lines ?? []));
    // A reconnect re-subscribes and the server replays the backlog; drop the stale copy.
    this.push.reconnected$.pipe(takeUntilDestroyed()).subscribe(() => this.store.set([]));
  }

  clear(): void {
    this.store.set([]);
  }

  private append(incoming: LogLine[]): void {
    if (incoming.length === 0) return;
    const added = incoming.map((l) => ({
      ...l,
      id: this.nextId++,
      attrs: formatAttrs(l.attrs),
    }));
    this.store.update((cur) => [...cur, ...added].slice(-LOG_LINE_CAP));
  }
}

function formatAttrs(attrs?: Record<string, unknown>): string | undefined {
  if (!attrs) return undefined;
  const parts = Object.entries(attrs).map(([k, v]) =>
    typeof v === 'object' && v !== null ? `${k}=${JSON.stringify(v)}` : `${k}=${String(v)}`,
  );
  return parts.length ? parts.join(' ') : undefined;
}
