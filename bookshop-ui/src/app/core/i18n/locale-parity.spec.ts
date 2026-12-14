import { describe, expect, it } from 'vitest';

import { DE_NAMESPACES } from './locales/de';
import { EN_NAMESPACES } from './locales/en';

describe('locale parity (en <-> de)', () => {
  it('both locales declare the same namespaces', () => {
    expect(Object.keys(DE_NAMESPACES).sort()).toEqual(Object.keys(EN_NAMESPACES).sort());
  });

  for (const ns of Object.keys(EN_NAMESPACES)) {
    it(`namespace "${ns}" has identical keys in en and de`, () => {
      const en = Object.keys(EN_NAMESPACES[ns]).sort();
      const de = Object.keys(DE_NAMESPACES[ns] ?? {}).sort();
      expect({
        missingInDe: en.filter((k) => !de.includes(k)),
        missingInEn: de.filter((k) => !en.includes(k)),
      }).toEqual({ missingInDe: [], missingInEn: [] });
    });
  }
});
