import { TestBed } from '@angular/core/testing';
import { describe, expect, it } from 'vitest';

import { ApiError } from '../../core/api/api';
import { ErrorBanner } from './error-banner';

/** Builds the component with one error bound, and returns its messages. */
function messagesFor(details: unknown): string[] {
  const fixture = TestBed.createComponent(ErrorBanner);
  fixture.componentRef.setInput(
    'error',
    new ApiError('VALIDATION_FAILED', 'Invalid', 400, details),
  );
  fixture.detectChanges();
  return fixture.componentInstance.messages();
}

describe('ErrorBanner', () => {
  it('renders the array of strings the server actually sends, without an index label', () => {
    const messages = messagesFor([
      'appName must not be empty',
      'defaultPageSize must be between 1 and 200',
    ]);

    expect(messages).toEqual([
      'appName must not be empty',
      'defaultPageSize must be between 1 and 200',
    ]);
    // The regression this replaced: Object.entries over an array yielded
    // "0: appName must not be empty".
    expect(messages.some((m) => m.startsWith('0:'))).toBe(false);
  });

  it('renders a field-keyed object as field: message, the shape §5 describes', () => {
    expect(messagesFor({ appName: 'must not be empty' })).toEqual(['appName: must not be empty']);
  });

  it('shows a bare string rather than discarding the only explanation given', () => {
    expect(messagesFor('the whole request was unparseable')).toEqual([
      'the whole request was unparseable',
    ]);
  });

  it('has nothing to list when details is null, which is the common case', () => {
    expect(messagesFor(null)).toEqual([]);
  });

  it('drops empty strings so the list never renders a blank bullet', () => {
    expect(messagesFor(['', 'real message'])).toEqual(['real message']);
  });
});
