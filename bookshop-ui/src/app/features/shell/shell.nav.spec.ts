import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { of } from 'rxjs';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { AuthService } from '../../core/auth/auth.service';
import { LibrariesService } from '../../core/services/libraries.service';
import { TasksService } from '../../core/services/tasks.service';
import { Shell } from './shell';

describe('Shell phone navigation drawer', () => {
  function setup() {
    TestBed.resetTestingModule();
    TestBed.configureTestingModule({
      providers: [
        provideRouter([{ path: '**', children: [] }]),
        {
          provide: AuthService,
          useValue: {
            user: () => ({ username: 'ann' }),
            isAdmin: () => true,
            settings: () => null,
            can: () => true,
            logout: () => of(undefined),
          },
        },
        { provide: LibrariesService, useValue: { list: () => of([]) } },
        { provide: TasksService, useValue: { watchList: () => of(null) } },
      ],
    });
    const fixture = TestBed.createComponent(Shell);
    document.body.appendChild(fixture.nativeElement);
    fixture.detectChanges();
    const el = fixture.nativeElement as HTMLElement;
    return {
      fixture,
      el,
      menu: el.querySelector<HTMLButtonElement>('.menu-btn') as HTMLButtonElement,
      rail: el.querySelector<HTMLElement>('#app-rail') as HTMLElement,
      close: el.querySelector<HTMLButtonElement>('.close-btn') as HTMLButtonElement,
    };
  }

  beforeEach(() => {
    document.body.innerHTML = '';
    document.body.style.overflow = '';
  });

  it('starts closed with a labelled, controlling Menu button', () => {
    const { menu, rail } = setup();
    expect(menu.getAttribute('aria-expanded')).toBe('false');
    expect(menu.getAttribute('aria-controls')).toBe(rail.id);
    expect(rail.classList.contains('open')).toBe(false);
  });

  it('opens from the button, moves focus in, and locks body scroll', () => {
    const { fixture, menu, rail, close } = setup();
    menu.click();
    fixture.detectChanges();
    expect(menu.getAttribute('aria-expanded')).toBe('true');
    expect(rail.classList.contains('open')).toBe(true);
    expect(document.activeElement).toBe(close);
    expect(document.body.style.overflow).toBe('hidden');
  });

  it('closes on Escape and returns focus to the Menu button', () => {
    const { fixture, menu, rail } = setup();
    menu.click();
    fixture.detectChanges();
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }));
    fixture.detectChanges();
    expect(rail.classList.contains('open')).toBe(false);
    expect(menu.getAttribute('aria-expanded')).toBe('false');
    expect(document.activeElement).toBe(menu);
    expect(document.body.style.overflow).toBe('');
  });

  it('closes on backdrop click and on the close button', () => {
    const { fixture, el, menu, rail, close } = setup();
    menu.click();
    fixture.detectChanges();
    el.querySelector<HTMLElement>('.scrim')?.click();
    fixture.detectChanges();
    expect(rail.classList.contains('open')).toBe(false);
    expect(document.activeElement).toBe(menu);

    menu.click();
    fixture.detectChanges();
    close.click();
    fixture.detectChanges();
    expect(rail.classList.contains('open')).toBe(false);
  });

  it('closes when a nav link is clicked', () => {
    const { fixture, menu, rail } = setup();
    menu.click();
    fixture.detectChanges();
    rail.querySelector<HTMLAnchorElement>('a[href="/authors"]')?.click();
    fixture.detectChanges();
    expect(rail.classList.contains('open')).toBe(false);
  });

  it('traps Tab inside the open drawer', () => {
    const { fixture, menu, rail, close } = setup();
    menu.click();
    fixture.detectChanges();
    const items = Array.from(rail.querySelectorAll<HTMLElement>('a[href], button'));
    const last = items[items.length - 1];

    last.focus();
    const forward = new KeyboardEvent('keydown', { key: 'Tab', bubbles: true, cancelable: true });
    last.dispatchEvent(forward);
    expect(forward.defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(items[0]);

    close.focus();
    const back = new KeyboardEvent('keydown', {
      key: 'Tab',
      shiftKey: true,
      bubbles: true,
      cancelable: true,
    });
    items[0].focus();
    items[0].dispatchEvent(back);
    expect(back.defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(last);
  });

  it('ignores Escape when closed', () => {
    const { menu } = setup();
    const spy = vi.spyOn(menu, 'focus');
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }));
    expect(spy).not.toHaveBeenCalled();
  });
});
