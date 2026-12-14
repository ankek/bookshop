import { ChangeDetectionStrategy, Component, input } from '@angular/core';

/** The screen a new installation sees most, so it carries the next action. */
@Component({
  selector: 'app-empty-state',
  changeDetection: ChangeDetectionStrategy.OnPush,
  template: `
    <div class="empty">
      <h2>{{ heading() }}</h2>
      <p class="muted">{{ description() }}</p>
      <ng-content />
    </div>
  `,
  styles: `
    .empty {
      display: flex;
      flex-direction: column;
      gap: 10px;
      align-items: center;
      padding: 64px 24px;
      border: 1px dashed var(--border-strong);
      border-radius: var(--radius-lg);
      text-align: center;
    }

    p {
      max-width: 46ch;
      margin: 0;
    }
  `,
})
export class EmptyState {
  readonly heading = input.required<string>();
  readonly description = input<string>('');
}
