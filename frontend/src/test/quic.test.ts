/// <reference types="vite/client" />
import { describe, expect, it } from 'vitest';

import { NetworkSettingsSchema } from '@/schemas/protocols';

// Mahsa-Core keeps xray's QUIC transport, which upstream dropped.
describe('quic transport', () => {
  it('fills the core defaults for a bare quic stream', () => {
    const parsed = NetworkSettingsSchema.parse({ network: 'quic', quicSettings: {} });
    expect(parsed).toEqual({
      network: 'quic',
      quicSettings: { security: 'none', key: '', header: { type: 'none' } },
    });
  });
});
