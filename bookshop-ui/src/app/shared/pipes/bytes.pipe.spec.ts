import { describe, expect, it } from 'vitest';

import { BytesPipe } from './bytes.pipe';

describe('BytesPipe', () => {
  const pipe = new BytesPipe();

  it('uses binary units so the value matches a file manager', () => {
    expect(pipe.transform(512)).toBe('512 B');
    expect(pipe.transform(1024)).toBe('1.0 KB');
    expect(pipe.transform(1536)).toBe('1.5 KB');
    expect(pipe.transform(1048576)).toBe('1.0 MB');
  });

  it('drops the decimal once the number is large enough not to need it', () => {
    expect(pipe.transform(1024 * 1024 * 12)).toBe('12 MB');
  });

  it('renders a missing size as a dash, not as zero bytes', () => {
    expect(pipe.transform(null)).toBe('—');
    expect(pipe.transform(undefined)).toBe('—');
  });
});
