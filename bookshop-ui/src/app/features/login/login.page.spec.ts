import { provideHttpClient } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { beforeEach, describe, expect, it } from 'vitest';

import { AuthService } from '../../core/auth/auth.service';
import { LoginPage } from './login.page';

describe('LoginPage session notice', () => {
  beforeEach(() => {
    localStorage.clear();
    TestBed.configureTestingModule({
      providers: [provideHttpClient(), provideHttpClientTesting(), provideRouter([])],
    });
  });

  function render() {
    const fixture = TestBed.createComponent(LoginPage);
    TestBed.inject(HttpTestingController)
      .match(() => true)
      .forEach((r) => r.flush({}));
    fixture.detectChanges();
    return fixture;
  }

  it('shows nothing by default', () => {
    const el: HTMLElement = render().nativeElement;
    expect(el.querySelector('[role="status"]')).toBeNull();
  });

  it('shows the revocation reason', () => {
    TestBed.inject(AuthService).signOutReason.set('revoked by admin');
    const el: HTMLElement = render().nativeElement;
    expect(el.querySelector('[role="status"]')?.textContent).toContain('revoked by admin');
  });

  it('shows the server identity line with the current host', () => {
    const el: HTMLElement = render().nativeElement;
    const line = el.querySelector('[data-testid="login-server"]')?.textContent ?? '';
    expect(line).toContain(window.location.host);
  });

  it('shows the generic message when no reason text was given', () => {
    TestBed.inject(AuthService).signOutReason.set('revoked');
    const el: HTMLElement = render().nativeElement;
    expect(el.querySelector('[role="status"]')?.textContent).toContain('ended by an administrator');
  });
});
