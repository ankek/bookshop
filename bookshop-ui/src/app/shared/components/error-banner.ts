import { ChangeDetectionStrategy, Component, computed, input } from '@angular/core';

import { ApiError } from '../../core/api/api';

/**
 * Renders a failed request.
 *
 * `VALIDATION_FAILED` carries its per-field messages in `details` (§5); showing
 * only the summary would hide the one thing the user needs to fix.
 *
 * Two shapes are accepted on purpose. Every handler in the Go server currently
 * sends an **array of strings** — "appName must not be empty" — where each
 * message already names its own field. api-structure.md §5 described `details`
 * as an object instead, and the earlier implementation here trusted that,
 * running Object.entries over the array and rendering the array *index* as the
 * field label: "0: appName must not be empty". Since the Java app's real shape
 * is still unknown (G1 never ran, §0), this handles both rather than betting on
 * one and mislabelling the other.
 */
@Component({
  selector: 'app-error-banner',
  changeDetection: ChangeDetectionStrategy.OnPush,
  template: `
    @if (error(); as err) {
      <div class="banner banner-error" role="alert">
        <div class="stack" style="gap: 4px">
          <strong>{{ err.message }}</strong>
          @if (messages().length) {
            <ul>
              @for (message of messages(); track $index) {
                <li>{{ message }}</li>
              }
            </ul>
          }
          <span class="mono faint">{{ err.code }}</span>
        </div>
      </div>
    }
  `,
  styles: `
    ul {
      margin: 0;
      padding-left: 18px;
    }
  `,
})
export class ErrorBanner {
  readonly error = input.required<ApiError | null>();

  readonly messages = computed(() => {
    const details = this.error()?.details;
    if (!details) return [];

    // The shape the server actually sends: each string names its own field.
    if (Array.isArray(details)) {
      return details.map((message) => String(message)).filter((message) => message.length > 0);
    }

    // A field-keyed object, as §5 describes. Render "field: message".
    if (typeof details === 'object') {
      return Object.entries(details as Record<string, unknown>).map(
        ([name, message]) => `${name}: ${String(message)}`,
      );
    }

    // A bare string is neither, but discarding it would hide the only
    // explanation the server offered.
    return [String(details)];
  });
}
