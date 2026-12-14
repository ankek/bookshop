import { TestBed } from '@angular/core/testing';
import { Observable, of } from 'rxjs';
import { Mock, beforeEach, describe, expect, it, vi } from 'vitest';

import { Api } from '../api/api';
import { ProviderHealth } from '../api/metadata.types';
import { ProvidersService } from './providers.service';

const health: ProviderHealth = {
  id: 'openlibrary',
  enabled: true,
  circuit: 'CLOSED',
  lastSuccessAt: '2026-11-01T10:00:00Z',
  lastErrorAt: null,
  lastError: null,
  requests24h: 12,
  failures24h: 0,
};

describe('ProvidersService', () => {
  let get: Mock<(path: string, params?: Record<string, unknown>) => Observable<unknown>>;
  let service: ProvidersService;

  beforeEach(() => {
    get = vi.fn(() => of({ providers: [health] }));
    TestBed.resetTestingModule();
    TestBed.configureTestingModule({ providers: [{ provide: Api, useValue: { get } }] });
    service = TestBed.inject(ProvidersService);
  });

  it('status GETs /metadata/providers and unwraps the list', () => {
    let result: ProviderHealth[] = [];
    service.status().subscribe((r) => (result = r));
    expect(get).toHaveBeenCalledWith('/metadata/providers');
    expect(result).toEqual([health]);
  });

  it('statusOf passes ?id= and returns the single entry', () => {
    let result: ProviderHealth | undefined;
    service.statusOf('openlibrary').subscribe((r) => (result = r));
    expect(get).toHaveBeenCalledWith('/metadata/providers', { id: 'openlibrary' });
    expect(result).toEqual(health);
  });
});
