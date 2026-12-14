import { ChangeDetectionStrategy, Component, computed, inject, signal } from '@angular/core';
import { takeUntilDestroyed, toSignal } from '@angular/core/rxjs-interop';

import { ApiError } from '../../core/api/api';
import { Page, Task, TaskStatus, isTerminal } from '../../core/api/types';
import { AuthService } from '../../core/auth/auth.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { I18nService } from '../../core/i18n/i18n.service';
import { TasksService } from '../../core/services/tasks.service';
import { EmptyState } from '../../shared/components/empty-state';
import { ErrorBanner } from '../../shared/components/error-banner';

@Component({
  selector: 'app-task-list-page',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [EmptyState, ErrorBanner, TranslatePipe],
  template: `
    <section class="stack">
      <header class="stack" style="gap: 2px">
        <h1>{{ 'admin.tasks.title' | t }}</h1>
        <span class="muted">
          {{ 'admin.tasks.subtitle' | t }}
        </span>
      </header>

      <app-error-banner [error]="error()" />

      @if (page(); as result) {
        @if (result.empty) {
          <app-empty-state
            [heading]="'admin.tasks.empty.heading' | t"
            [description]="'admin.tasks.empty.description' | t"
          />
        } @else {
          <div class="card">
            <table class="table">
              <thead>
                <tr>
                  <th>{{ 'admin.tasks.col.task' | t }}</th>
                  <th>{{ 'admin.tasks.col.status' | t }}</th>
                  <th>{{ 'admin.tasks.col.progress' | t }}</th>
                  <th>{{ 'admin.tasks.col.started' | t }}</th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                @for (task of result.content; track task.id) {
                  <tr>
                    <td>
                      <span class="stack" style="gap: 2px">
                        <span class="name">{{ label(task.type) }}</span>
                        <span class="mono faint truncate">{{ task.id }}</span>
                      </span>
                    </td>
                    <td>
                      <span class="status" [class]="statusClass(task.status)">
                        {{ statusLabel(task.status) }}
                      </span>
                      @if (task.error) {
                        <div class="faint">{{ task.error }}</div>
                      }
                    </td>
                    <td style="min-width: 200px">
                      <span class="stack" style="gap: 4px">
                        <span class="muted">
                          {{ progressLabel(task) }}
                        </span>
                        @if (!terminal(task)) {
                          <span class="bar">
                            <span [style.width.%]="percent(task)"></span>
                          </span>
                          <span class="mono faint truncate">{{ task.progress.currentFile }}</span>
                        }
                      </span>
                    </td>
                    <td class="muted">{{ when(task.startedAt) }}</td>
                    <td style="text-align: right">
                      @if (!terminal(task) && canManage()) {
                        <button class="btn btn-ghost btn-sm" (click)="cancel(task)">
                          {{ 'admin.tasks.cancel' | t }}
                        </button>
                      }
                    </td>
                  </tr>
                }
              </tbody>
            </table>
          </div>
        }
      } @else if (!error()) {
        <p class="muted">{{ 'admin.tasks.loading' | t }}</p>
      }
    </section>
  `,
  styles: `
    .name {
      font-weight: 550;
    }

    .bar {
      display: block;
      overflow: hidden;
      height: 5px;
      border-radius: 999px;
      background: var(--surface-sunken);
    }

    .bar span {
      display: block;
      height: 100%;
      background: var(--accent);
      transition: width 0.3s ease;
    }
  `,
})
export class TaskListPage {
  private readonly tasks = inject(TasksService);
  private readonly auth = inject(AuthService);
  private readonly i18n = inject(I18nService);

  readonly error = signal<ApiError | null>(null);
  readonly canManage = computed(() => this.auth.can('CAN_MANAGE_TASKS'));

  readonly page = toSignal<Page<Task> | null>(
    this.tasks.watchList(25, 1500, (error) => this.error.set(error)).pipe(takeUntilDestroyed()),
    { initialValue: null },
  );

  label(type: string): string {
    return type
      .toLowerCase()
      .replace(/_/g, ' ')
      .replace(/^./, (c) => c.toUpperCase());
  }

  statusLabel(status: TaskStatus): string {
    switch (status) {
      case 'QUEUED':
        return this.i18n.t('admin.tasks.status.queued');
      case 'RUNNING':
        return this.i18n.t('admin.tasks.status.running');
      case 'COMPLETED':
        return this.i18n.t('admin.tasks.status.completed');
      case 'FAILED':
        return this.i18n.t('admin.tasks.status.failed');
      case 'CANCELLED':
        return this.i18n.t('admin.tasks.status.cancelled');
    }
  }

  progressLabel(task: Task): string {
    const { processed, total } = task.progress;
    return total
      ? this.i18n.t('admin.tasks.progress.of', { processed, total })
      : this.i18n.t('admin.tasks.progress', { processed });
  }

  terminal(task: Task): boolean {
    return isTerminal(task.status);
  }

  statusClass(status: TaskStatus): string {
    if (status === 'COMPLETED') return 'status-ok';
    if (status === 'FAILED') return 'status-failed';
    if (status === 'RUNNING' || status === 'QUEUED') return 'status-running';
    return 'status-idle';
  }

  percent(task: Task): number {
    const { processed, total } = task.progress;
    return total > 0 ? Math.min(100, Math.round((processed / total) * 100)) : 0;
  }

  when(iso: string): string {
    return new Date(iso).toLocaleString();
  }

  cancel(task: Task): void {
    this.tasks.cancel(task.id).subscribe({
      error: (error: ApiError) => this.error.set(error),
    });
  }
}
