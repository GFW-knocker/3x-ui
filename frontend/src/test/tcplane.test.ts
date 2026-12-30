/// <reference types="vite/client" />
import { describe, expect, it } from 'vitest';

import { retargetHyTcpTls } from '@/lib/xray/protocol-capabilities';
import { TcpLanePortsSchema } from '@/schemas/protocols/stream/tcplane';

describe('retargetHyTcpTls', () => {
  const newTls = () => ({ certificates: [{ certificateFile: '/c.crt', keyFile: '/c.key' }] });

  it('puts a plain stream that moves onto hytcp on TLS offering h3', () => {
    const out: Record<string, unknown> = retargetHyTcpTls(
      { network: 'hytcp', security: 'none' },
      'tcp',
      newTls,
    );
    expect(out.security).toBe('tls');
    expect(out.tlsSettings).toEqual({ ...newTls(), alpn: ['h3'] });
  });

  it('keeps the TLS settings it had but swaps an h2 ALPN for h3', () => {
    const tls = { serverName: 'h.example.test', alpn: ['h2', 'http/1.1'] };
    const out: Record<string, unknown> = retargetHyTcpTls(
      { network: 'hytcp', security: 'tls', tlsSettings: tls },
      'tcp',
      newTls,
    );
    expect(out.tlsSettings).toEqual({ serverName: 'h.example.test', alpn: ['h3'] });
  });

  it('drops REALITY, which the hysteria transport cannot carry', () => {
    const out: Record<string, unknown> = retargetHyTcpTls(
      { network: 'hytcp', security: 'reality', realitySettings: { target: 'x:443' } },
      'tcp',
      newTls,
    );
    expect(out.security).toBe('tls');
    expect(out).not.toHaveProperty('realitySettings');
  });

  it('gives back the default ALPN when a stream leaves hytcp with h3 only', () => {
    const tls = { serverName: 'h.example.test', alpn: ['h3'] };
    const out: Record<string, unknown> = retargetHyTcpTls(
      { network: 'ws', security: 'tls', tlsSettings: tls },
      'hytcp',
      newTls,
    );
    expect(out.tlsSettings).toEqual({ serverName: 'h.example.test', alpn: ['h2', 'http/1.1'] });
  });

  it('keeps h3 when a hysteria stream moves from hytcp back to UDP', () => {
    const stream = { network: 'hysteria', security: 'tls', tlsSettings: { alpn: ['h3'] } };
    expect(retargetHyTcpTls(stream, 'hytcp', newTls)).toBe(stream);
  });

  it('leaves an h3 ALPN the user chose on another transport alone', () => {
    const stream = { network: 'xhttp', security: 'tls', tlsSettings: { alpn: ['h3'] } };
    expect(retargetHyTcpTls(stream, 'tcp', newTls)).toBe(stream);
  });
});

// The core parses lane ports as a PortList and opens one listener per port, refusing
// more than 1024; a bad value fails the whole config, not just the one inbound.
describe('TcpLanePortsSchema', () => {
  const issue = (value: unknown) => {
    const result = TcpLanePortsSchema.safeParse(value);
    return result.success ? null : result.error.issues[0]?.message;
  };

  it('accepts ports and ranges up to 1024 listeners', () => {
    for (const value of [
      undefined,
      '',
      4000,
      '3000-3010,4000',
      ' 3000 , 3002-3003 ',
      '20000-21023',
    ])
      expect(issue(value)).toBeNull();
  });

  it('refuses a list the core cannot parse', () => {
    for (const value of ['3000-abc', '70000', 'abc', '3000-3001-3002'])
      expect(issue(value)).toBe('pages.inbounds.form.lanePortsInvalid');
  });

  it('refuses more than 1024 ports, counting the way the core expands them', () => {
    expect(issue('20000-21024')).toBe('pages.inbounds.form.lanePortsTooMany');
    expect(issue('20000-20600,20000-20600')).toBe('pages.inbounds.form.lanePortsTooMany');
  });
});
