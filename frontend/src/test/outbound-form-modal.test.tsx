import { describe, it, expect, vi } from 'vitest';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { EditorView } from '@codemirror/view';
import { QueryClientProvider } from '@tanstack/react-query';

import { ThemeProvider } from '@/hooks/useTheme';
import OutboundFormModal from '@/pages/xray/outbounds/OutboundFormModal';
import {
  renderWithProviders,
  fieldLabels,
  listSelectOptions,
  chooseSelectOption,
  makeTestQueryClient,
} from './test-utils';

function renderModal(outbound: Record<string, unknown> | null = null) {
  return renderWithProviders(
    <OutboundFormModal
      open
      outbound={outbound}
      existingTags={[]}
      onClose={() => {}}
      onConfirm={() => {}}
    />,
  );
}

function formItemByLabel(label: string): Element | undefined {
  return Array.from(document.querySelectorAll('.ant-form-item')).find(
    (el) => (el.querySelector('.ant-form-item-label label')?.textContent ?? '').trim() === label,
  );
}

function chooseOptionByLabel(label: string, optionText: string) {
  const native = formItemByLabel(label)?.querySelector('select');
  if (native) {
    const option = Array.from(native.options).find((item) => item.text === optionText);
    if (!option) throw new Error(`Option '${optionText}' not found for ${label}`);
    fireEvent.change(native, { target: { value: option.value } });
    return;
  }
  const select = formItemByLabel(label)?.querySelector('.ant-select');
  if (!select) throw new Error(`${label} select not found`);
  fireEvent.mouseDown(select.querySelector('.ant-select-selector') ?? select);
  const option = Array.from(document.querySelectorAll('.ant-select-item-option')).find(
    (o) => (o.getAttribute('title') ?? o.textContent ?? '').trim() === optionText,
  );
  if (!option) throw new Error(`Option '${optionText}' not found for ${label}`);
  fireEvent.click(option);
}

function toggleSwitch(label: string) {
  const item = Array.from(document.querySelectorAll('.ant-form-item')).find(
    (el) => (el.querySelector('.ant-form-item-label label')?.textContent ?? '').trim() === label,
  );
  const control = item?.querySelector('.ant-switch');
  if (!control) throw new Error(`${label} switch not found`);
  fireEvent.click(control);
}

function selectInFormItem(label: string): HTMLElement {
  const item = Array.from(document.querySelectorAll('.ant-form-item')).find(
    (el) => (el.querySelector('.ant-form-item-label label')?.textContent ?? '').trim() === label,
  );
  const select = item?.querySelector('.ant-select') as HTMLElement | null;
  if (!select) throw new Error(`${label} select not found`);
  return select;
}

function openFormItemOptions(label: string): Element[] {
  const select = selectInFormItem(label);
  fireEvent.mouseDown((select.querySelector('.ant-select-selector') ?? select) as HTMLElement);
  return Array.from(
    document.querySelectorAll(
      '.ant-select-dropdown:not(.ant-select-dropdown-hidden) .ant-select-item-option',
    ),
  );
}

const optionText = (o: Element) => (o.getAttribute('title') ?? o.textContent ?? '').trim();

async function flushUi() {
  await act(async () => {
    await new Promise((r) => setTimeout(r, 0));
  });
}

describe('OutboundFormModal', () => {
  it('shows sanitized line/category JSON validation feedback without leaking secrets', async () => {
    const save = vi.fn();
    renderWithProviders(
      <OutboundFormModal
        open
        outbound={null}
        existingTags={[]}
        onClose={() => {}}
        onConfirm={save}
      />,
    );
    fireEvent.click(screen.getByRole('tab', { name: 'JSON' }));
    const content = await screen.findByRole('textbox', { name: 'JSON editor' });
    const view = EditorView.findFromDOM(content);
    if (!view) throw new Error('CodeMirror editor not mounted');
    const secret = 'SUPER_SECRET_OVPN_PASS_42';
    const malformed = `{\n  "tag": "vpn",\n  "protocol": "openvpn",\n  "settings": {\n    "password": ${secret}\n  }\n}`;
    act(() => {
      view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: malformed } });
    });
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Create' }));
    });
    expect(save).not.toHaveBeenCalled();
    await waitFor(() => expect(document.body.textContent ?? '').toContain('JSON:'));
    const messageText = document.querySelector('.ant-message')?.textContent ?? '';
    expect(messageText).toContain('JSON:');
    expect(messageText).not.toContain(secret);
    expect(messageText).not.toContain('SUPER_SECRET');
  });

  it('field structure differs per protocol (not a vacuous snapshot loop)', async () => {
    renderModal(null);
    const protocols = listSelectOptions('protocol');
    expect(protocols.length).toBeGreaterThan(3);

    const labelsByProto: Record<string, string[]> = {};
    for (const proto of protocols) {
      chooseSelectOption('protocol', proto);
      // Flush antd Form.useWatch('protocol') so protocol-specific fields render before
      // reading; otherwise every iteration sees the same default (vless) DOM.
      await act(async () => {
        await new Promise((r) => setTimeout(r, 0));
      });
      labelsByProto[proto] = fieldLabels();
    }

    // Distinct protocols must yield distinct field sets (a vacuous loop is all-identical).
    const distinctShapes = new Set(Object.values(labelsByProto).map((l) => l.join('|')));
    expect(distinctShapes.size).toBeGreaterThan(1);

    // vless carries an Encryption field; wireguard does not — proves real protocol switching.
    if (labelsByProto.vless) {
      expect(labelsByProto.vless).toContain('Encryption');
    }
    if (labelsByProto.wireguard) {
      expect(labelsByProto.wireguard).not.toContain('Encryption');
    }
  }, 30000); // iterates every protocol, re-rendering a heavy modal each time — slow on CI runners

  // Freedom's card and the Transport tab's Sockopts block both write
  // sockopt.domainStrategy, so freedom must show only one control for it.
  it('hides the Transport sockopt strategy for freedom', () => {
    renderModal({ protocol: 'freedom', tag: 'direct', settings: {} });
    toggleSwitch('Sockopts');

    expect(fieldLabels()).toContain('Sockopts');
    expect(fieldLabels()).not.toContain('Domain Strategy');
    expect(fieldLabels()).toContain('Strategy');
  });

  it('keeps the Transport sockopt strategy for protocols without a card field', () => {
    renderModal({ protocol: 'vless', tag: 'proxy', settings: {} });
    toggleSwitch('Sockopts');

    expect(fieldLabels()).toContain('Domain Strategy');
  });

  // The core migrates freedom's outbound-root targetStrategy into the very same
  // sockopt.domainStrategy the card writes, so the modal must not offer both.
  it('offers freedom one strategy knob and other protocols the root one', async () => {
    renderModal(null);

    chooseSelectOption('protocol', 'freedom');
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
    const freedomLabels = fieldLabels();
    expect(freedomLabels).toContain('Strategy');
    expect(freedomLabels).not.toContain('Target Strategy');

    chooseSelectOption('protocol', 'vless');
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(fieldLabels()).toContain('Target Strategy');
  });

  it('saves a vless reverse outbound while reverse sniffing stays disabled', async () => {
    const onConfirm = vi.fn();
    renderWithProviders(
      <OutboundFormModal
        open
        outbound={{
          protocol: 'vless',
          tag: 'reverse-out',
          settings: {
            address: 'example.com',
            port: 443,
            id: 'c9f0c2d0-0000-4000-8000-000000000000',
            encryption: 'none',
            reverse: { tag: 'r1', sniffing: {} },
          },
          streamSettings: { network: 'tcp', security: 'none' },
        }}
        existingTags={[]}
        onClose={() => {}}
        onConfirm={onConfirm}
      />,
    );
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    const ok = document.querySelector('.ant-modal-footer .ant-btn-primary') as HTMLElement;
    expect(ok).toBeTruthy();
    await act(async () => {
      fireEvent.click(ok);
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    expect(onConfirm).toHaveBeenCalledTimes(1);
    const payload = onConfirm.mock.calls[0][0] as {
      settings: { reverse?: { tag?: string } };
    };
    expect(payload.settings.reverse?.tag).toBe('r1');
  });

  // xray-core 26.10.10 reads a 26.9.30 xdns mask as no domain at all, so the mask editor
  // lifts it to names/addrs on open and must keep those keys registered through the save.
  it('saves a legacy xdns mask in the names/addrs shape', async () => {
    const onConfirm = vi.fn();
    const queryClient = makeTestQueryClient();
    const outbound = {
      protocol: 'vless',
      tag: 'dns-tunnel',
      settings: {
        address: 'example.com',
        port: 53,
        id: 'c9f0c2d0-0000-4000-8000-000000000000',
        encryption: 'none',
      },
      streamSettings: {
        network: 'kcp',
        security: 'none',
        kcpSettings: { mtu: 130, tti: 50 },
        finalmask: {
          udp: [
            {
              type: 'xdns',
              settings: {
                domains: [{ name: 't.example.com', types: [16], edns0: 1232 }],
                resolvers: [{ type: 'udp', settings: { addr: '8.8.8.8:53' } }],
              },
            },
          ],
        },
      },
    };
    const tree = (open: boolean) => (
      <QueryClientProvider client={queryClient}>
        <ThemeProvider>
          <OutboundFormModal
            open={open}
            outbound={outbound}
            existingTags={[]}
            onClose={() => {}}
            onConfirm={onConfirm}
          />
        </ThemeProvider>
      </QueryClientProvider>
    );
    // The panel keeps the modal mounted and flips `open`; mounting it already open lets
    // the add-mode transport seed replace the edited outbound's kcp stream with tcp.
    const { rerender } = render(tree(false));
    rerender(tree(true));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    const ok = document.querySelector('.ant-modal-footer .ant-btn-primary') as HTMLElement;
    await act(async () => {
      fireEvent.click(ok);
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    expect(onConfirm).toHaveBeenCalledTimes(1);
    const payload = onConfirm.mock.calls[0][0] as {
      streamSettings: { finalmask: { udp: Array<{ type: string; settings: unknown }> } };
    };
    expect(payload.streamSettings.finalmask.udp).toEqual([
      {
        type: 'xdns',
        settings: {
          domains: [{ names: ['t.example.com'], types: [16], edns0: 1232 }],
          resolvers: [{ addrs: ['udp://8.8.8.8:53'] }],
        },
      },
    ]);
  });

  // The mask editor drops every xdns key without a registered field, so the DoH resolver
  // options (#7140) and Mahsa-Core's alphabet would vanish on the next save.
  it('keeps xdns DoH resolver options and alphabet through a save', async () => {
    const onConfirm = vi.fn();
    const queryClient = makeTestQueryClient();
    const xdns = {
      type: 'xdns',
      settings: {
        domains: [
          {
            names: ['t.example.com'],
            types: [1],
            edns0: 1232,
            alphabet: 'zyxwvutsrqponmlkjihgfedcba765432',
          },
        ],
        resolvers: [
          {
            addrs: ['https://dns.google/dns-query'],
            worker: 8,
            tlsConfig: { serverName: 'dns.google' },
            quicConfig: { congestion: 'bbr' },
          },
        ],
        extraPoll: 1,
      },
    };
    const outbound = {
      protocol: 'vless',
      tag: 'dns-tunnel',
      settings: {
        vnext: [
          {
            address: 'example.com',
            port: 53,
            users: [{ id: 'c9f0c2d0-0000-4000-8000-000000000000', encryption: 'none' }],
          },
        ],
      },
      streamSettings: {
        network: 'kcp',
        security: 'none',
        kcpSettings: { mtu: 130, tti: 50 },
        finalmask: { udp: [xdns] },
      },
    };
    const tree = (open: boolean) => (
      <QueryClientProvider client={queryClient}>
        <ThemeProvider>
          <OutboundFormModal
            open={open}
            outbound={outbound}
            existingTags={[]}
            onClose={() => {}}
            onConfirm={onConfirm}
          />
        </ThemeProvider>
      </QueryClientProvider>
    );
    const { rerender } = render(tree(false));
    rerender(tree(true));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    const ok = document.querySelector('.ant-modal-footer .ant-btn-primary') as HTMLElement;
    await act(async () => {
      fireEvent.click(ok);
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    expect(onConfirm).toHaveBeenCalledTimes(1);
    const payload = onConfirm.mock.calls[0][0] as {
      streamSettings: { finalmask: { udp: unknown[] } };
    };
    expect(payload.streamSettings.finalmask.udp).toEqual([xdns]);
  });

  // A vless outbound dials the hysteria transport with its own auth over TLS on h3;
  // its old h2 ALPN would fail the HTTP/3 handshake with the server.
  it('moves a vless outbound onto hytcp keeping its SNI and switching ALPN to h3', async () => {
    const onConfirm = vi.fn();
    const queryClient = makeTestQueryClient();
    const outbound = {
      protocol: 'vless',
      tag: 'hy-out',
      settings: {
        vnext: [
          {
            address: 'example.com',
            port: 443,
            users: [{ id: 'c9f0c2d0-0000-4000-8000-000000000000', encryption: 'none' }],
          },
        ],
      },
      streamSettings: {
        network: 'tcp',
        security: 'tls',
        tlsSettings: { serverName: 'example.com', alpn: ['h2', 'http/1.1'] },
      },
    };
    const tree = (open: boolean) => (
      <QueryClientProvider client={queryClient}>
        <ThemeProvider>
          <OutboundFormModal
            open={open}
            outbound={outbound}
            existingTags={[]}
            onClose={() => {}}
            onConfirm={onConfirm}
          />
        </ThemeProvider>
      </QueryClientProvider>
    );
    const { rerender } = render(tree(false));
    rerender(tree(true));
    await flushUi();

    const hytcp = openFormItemOptions('Transmission').find(
      (o) => optionText(o) === 'Hysteria over TCP lanes',
    );
    if (!hytcp) throw new Error('vless outbound offers no hytcp transport');
    fireEvent.click(hytcp);
    await flushUi();
    fireEvent.change(screen.getByLabelText('Auth password'), { target: { value: 'hyauth' } });
    await act(async () => {
      fireEvent.click(document.querySelector('.ant-modal-footer .ant-btn-primary') as HTMLElement);
    });
    await flushUi();

    expect(onConfirm).toHaveBeenCalledTimes(1);
    const payload = onConfirm.mock.calls[0][0] as { streamSettings: Record<string, unknown> };
    expect(payload.streamSettings).toMatchObject({
      network: 'hytcp',
      security: 'tls',
      hytcpSettings: { auth: 'hyauth' },
      tlsSettings: { serverName: 'example.com', alpn: ['h3'] },
    });
  });

  it('offers trojan both lane transports', async () => {
    renderModal({
      protocol: 'trojan',
      tag: 't-out',
      settings: { servers: [{ address: 'example.com', port: 443, password: 'p' }] },
      streamSettings: { network: 'tcp', security: 'none' },
    });
    await flushUi();
    const options = openFormItemOptions('Transmission').map(optionText);
    expect(options).toContain('QUIC over TCP lanes');
    expect(options).toContain('Hysteria over TCP lanes');
  });

  it('keeps hytcp off the shadowsocks transport list', async () => {
    renderModal({
      protocol: 'shadowsocks',
      tag: 'ss-out',
      settings: {
        servers: [{ address: 'example.com', port: 443, method: 'aes-128-gcm', password: 'p' }],
      },
      streamSettings: { network: 'tcp', security: 'none' },
    });
    await flushUi();
    const options = openFormItemOptions('Transmission').map(optionText);
    expect(options).toContain('QUIC over TCP lanes');
    expect(options).not.toContain('Hysteria over TCP lanes');
  });

  // xray-core 26.10.10 verifies TLS against its bundled roots, not the OS store, so an
  // outbound to a server signed by a privately installed CA needs useSystemCA set.
  it('saves useSystemCA from the TLS switch', async () => {
    const onConfirm = vi.fn();
    const queryClient = makeTestQueryClient();
    const outbound = {
      protocol: 'vless',
      tag: 'tls-out',
      settings: {
        address: 'example.com',
        port: 443,
        id: 'c9f0c2d0-0000-4000-8000-000000000000',
        encryption: 'none',
      },
      streamSettings: {
        network: 'tcp',
        security: 'tls',
        tlsSettings: { serverName: 'example.com' },
      },
    };
    const tree = (open: boolean) => (
      <QueryClientProvider client={queryClient}>
        <ThemeProvider>
          <OutboundFormModal
            open={open}
            outbound={outbound}
            existingTags={[]}
            onClose={() => {}}
            onConfirm={onConfirm}
          />
        </ThemeProvider>
      </QueryClientProvider>
    );
    const { rerender } = render(tree(false));
    rerender(tree(true));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    toggleSwitch('Use system CA');
    const ok = document.querySelector('.ant-modal-footer .ant-btn-primary') as HTMLElement;
    await act(async () => {
      fireEvent.click(ok);
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    expect(onConfirm).toHaveBeenCalledTimes(1);
    const payload = onConfirm.mock.calls[0][0] as {
      streamSettings: { tlsSettings: { serverName?: string; useSystemCA?: boolean } };
    };
    expect(payload.streamSettings.tlsSettings).toMatchObject({
      serverName: 'example.com',
      useSystemCA: true,
    });
  });

  // xray-core reads Google Drive's three secrets by position (ClientID, ClientSecret,
  // RefreshToken); a misordered list fails OAuth only when the tunnel first dials.
  it('gates Flow and Multiplex on the flow the transport can actually carry', async () => {
    const vless = (encryption: string, streamSettings: Record<string, unknown>) => ({
      protocol: 'vless',
      tag: 'flow-out',
      settings: {
        address: 'example.com',
        port: 443,
        id: 'c9f0c2d0-0000-4000-8000-000000000000',
        flow: 'xtls-rprx-vision',
        encryption,
      },
      streamSettings,
    });
    const openModal = async (outbound: Record<string, unknown>) => {
      const queryClient = makeTestQueryClient();
      const tree = (open: boolean) => (
        <QueryClientProvider client={queryClient}>
          <ThemeProvider>
            <OutboundFormModal
              open={open}
              outbound={outbound}
              existingTags={[]}
              onClose={() => {}}
              onConfirm={() => {}}
            />
          </ThemeProvider>
        </QueryClientProvider>
      );
      const view = render(tree(false));
      view.rerender(tree(true));
      await act(async () => {
        await new Promise((r) => setTimeout(r, 0));
      });
      return view;
    };

    const ws = await openModal(
      vless('none', { network: 'ws', security: 'tls', wsSettings: { path: '/' } }),
    );
    expect(formItemByLabel('Transmission')?.textContent).toContain('WebSocket');
    expect(formItemByLabel('Flow')).toBeUndefined();
    expect(formItemByLabel('Multiplex')).toBeDefined();
    ws.unmount();

    const xhttp = await openModal(
      vless('mlkem768x25519plus.native.0rtt.key', {
        network: 'xhttp',
        security: 'none',
        xhttpSettings: { path: '/', mode: 'auto' },
      }),
    );
    expect(formItemByLabel('Flow')).toBeDefined();
    xhttp.unmount();

    // xray-core 26.10.17 (#7182) refuses a flow on XDRIVE even inside VLESS encryption.
    await openModal(
      vless('mlkem768x25519plus.native.0rtt.key', {
        network: 'xdrive',
        security: 'none',
        xdriveSettings: { service: 'local', remoteFolder: '/srv/drive' },
      }),
    );
    expect(formItemByLabel('Transmission')?.textContent).toContain('XDRIVE');
    expect(formItemByLabel('Flow')).toBeUndefined();
  });

  // xray-core 26.10.17 (#7182) carries only VLESS over XDRIVE.
  it('offers XDRIVE only to a VLESS outbound', async () => {
    const transmissionOptions = async (protocol: string) => {
      const queryClient = makeTestQueryClient();
      const outbound = {
        protocol,
        tag: 'out',
        settings: {
          address: 'example.com',
          port: 443,
          id: 'c9f0c2d0-0000-4000-8000-000000000000',
          encryption: 'none',
        },
        streamSettings: { network: 'tcp', security: 'none' },
      };
      const tree = (open: boolean) => (
        <QueryClientProvider client={queryClient}>
          <ThemeProvider>
            <OutboundFormModal
              open={open}
              outbound={outbound}
              existingTags={[]}
              onClose={() => {}}
              onConfirm={() => {}}
            />
          </ThemeProvider>
        </QueryClientProvider>
      );
      const view = render(tree(false));
      view.rerender(tree(true));
      await act(async () => {
        await new Promise((r) => setTimeout(r, 0));
      });
      const select = formItemByLabel('Transmission')?.querySelector('.ant-select');
      if (!select) throw new Error('Transmission select not found');
      fireEvent.mouseDown(select.querySelector('.ant-select-selector') ?? select);
      const options = Array.from(document.querySelectorAll('.ant-select-item-option')).map((o) =>
        (o.getAttribute('title') ?? o.textContent ?? '').trim(),
      );
      view.unmount();
      return options;
    };

    expect(await transmissionOptions('vmess')).not.toContain('XDRIVE');
    expect(await transmissionOptions('vless')).toContain('XDRIVE');
  });

  it('saves an XDRIVE stream picked in the transmission selector', async () => {
    const onConfirm = vi.fn();
    const queryClient = makeTestQueryClient();
    const outbound = {
      protocol: 'vless',
      tag: 'drive-out',
      settings: {
        address: 'example.com',
        port: 443,
        id: 'c9f0c2d0-0000-4000-8000-000000000000',
        encryption: 'none',
        multiplex: {
          maxInnerConns: 32,
          xudpMaxInnerConns: 16,
          xudpProxyUDP443: 'skip',
          maxReuseTimes: 256,
          xudpMaxReuseTimes: 512,
        },
      },
      streamSettings: { network: 'tcp', security: 'none' },
    };
    const tree = (open: boolean) => (
      <QueryClientProvider client={queryClient}>
        <ThemeProvider>
          <OutboundFormModal
            open={open}
            outbound={outbound}
            existingTags={[]}
            onClose={() => {}}
            onConfirm={onConfirm}
          />
        </ThemeProvider>
      </QueryClientProvider>
    );
    const { rerender } = render(tree(false));
    rerender(tree(true));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    chooseOptionByLabel('Transmission', 'XDRIVE');
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
    for (const [label, value] of [
      ['Remote folder', 'xray-tunnel'],
      ['Client ID', 'id.apps.googleusercontent.com'],
      ['Client secret', 'client-secret'],
      ['Refresh token', 'refresh-token'],
    ]) {
      fireEvent.change(screen.getByLabelText(label), { target: { value } });
    }
    const ok = document.querySelector('.ant-modal-footer .ant-btn-primary') as HTMLElement;
    await act(async () => {
      fireEvent.click(ok);
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    expect(onConfirm).toHaveBeenCalledTimes(1);
    const payload = onConfirm.mock.calls[0][0] as {
      settings: Record<string, unknown>;
      streamSettings: Record<string, unknown>;
    };
    expect(payload.streamSettings).toMatchObject({
      network: 'xdrive',
      xdriveSettings: {
        service: 'google-drive',
        remoteFolder: 'xray-tunnel',
        secrets: ['id.apps.googleusercontent.com', 'client-secret', 'refresh-token'],
      },
    });
    // The core refuses "skip" on XDRIVE (validateXDrive), so choosing the transport drops it.
    expect(payload.settings.multiplex).toEqual({
      maxInnerConns: 32,
      xudpMaxInnerConns: 16,
      xudpProxyUDP443: 'reject',
      maxReuseTimes: 256,
      xudpMaxReuseTimes: 512,
    });
  });
});

// Each finalRules key needs a registered field, or the save drops it and the rule changes meaning.
describe('OutboundFormModal freedom firewall', () => {
  it('opens a pasted firewall and saves its replies', async () => {
    const onConfirm = vi.fn();
    const outbound = {
      protocol: 'freedom',
      tag: 'direct',
      settings: {
        firewall: [
          { action: 'block', ip: ['geoip:private'], logLevel: 'info', reply: { type: 'http' } },
          {
            action: 'block',
            port: '25',
            reply: { type: 'custom', customResponseData: 'SFRUUA==' },
          },
        ],
      },
    };
    const queryClient = makeTestQueryClient();
    const tree = (open: boolean) => (
      <QueryClientProvider client={queryClient}>
        <ThemeProvider>
          <OutboundFormModal
            open={open}
            outbound={outbound}
            existingTags={[]}
            onClose={() => {}}
            onConfirm={onConfirm}
          />
        </ThemeProvider>
      </QueryClientProvider>
    );
    const { rerender } = render(tree(false));
    rerender(tree(true));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    fireEvent.change(screen.getByLabelText('Custom response (base64)'), {
      target: { value: 'T0s=' },
    });
    await act(async () => {
      fireEvent.click(document.querySelector('.ant-modal-footer .ant-btn-primary') as HTMLElement);
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    expect(onConfirm).toHaveBeenCalledTimes(1);
    expect(onConfirm.mock.calls[0][0].settings).toEqual({
      finalRules: [
        { action: 'block', ip: ['geoip:private'], logLevel: 'info', reply: { type: 'http' } },
        { action: 'block', port: '25', reply: { type: 'custom', customResponseData: 'T0s=' } },
      ],
    });
  });
});

// xray-core 26.12.22 (#7532, #7281) runs a direct outbound's sockets through finalmask: "turn"
// relays its UDP and "proxy-protocol" replaces settings.proxyProtocol on its TCP.
describe('OutboundFormModal freedom finalmask', () => {
  it('keeps every turn and proxy-protocol key across an edit', async () => {
    const onConfirm = vi.fn();
    const turn = {
      servers: [
        { server: 'turn-a.test:3478', username: 'u1', password: 'p1' },
        { server: 'turn-b.test:3478', username: 'u2', password: 'p2' },
      ],
      timeout: 5000,
      lifetime: 600,
      idle: 300,
      noChannelBind: true,
    };
    const outbound = {
      protocol: 'freedom',
      tag: 'direct',
      settings: {},
      streamSettings: {
        finalmask: {
          tcp: [{ type: 'proxy-protocol', settings: { version: 1 } }],
          udp: [{ type: 'turn', settings: turn }],
        },
      },
    };
    const queryClient = makeTestQueryClient();
    const tree = (open: boolean) => (
      <QueryClientProvider client={queryClient}>
        <ThemeProvider>
          <OutboundFormModal
            open={open}
            outbound={outbound}
            existingTags={[]}
            onClose={() => {}}
            onConfirm={onConfirm}
          />
        </ThemeProvider>
      </QueryClientProvider>
    );
    const { rerender } = render(tree(false));
    rerender(tree(true));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    fireEvent.change(document.getElementById('finalmask_udp_0_settings_servers_1_username')!, {
      target: { value: 'u3' },
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
    await act(async () => {
      fireEvent.click(document.querySelector('.ant-modal-footer .ant-btn-primary') as HTMLElement);
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    expect(onConfirm).toHaveBeenCalledTimes(1);
    expect(onConfirm.mock.calls[0][0].streamSettings).toEqual({
      finalmask: {
        tcp: [{ type: 'proxy-protocol', settings: { version: 1 } }],
        udp: [
          {
            type: 'turn',
            settings: {
              ...turn,
              servers: [turn.servers[0], { ...turn.servers[1], username: 'u3' }],
            },
          },
        ],
      },
    });
  });
});

// xray-core 26.10.17 (#7182) renamed the service "google-drive"; an outbound saved before still
// says "Google Drive", which the editor lifts so its secrets stay editable.
describe('OutboundFormModal XDRIVE service name', () => {
  it('opens a stored "Google Drive" outbound under the new service name', async () => {
    const onConfirm = vi.fn();
    const queryClient = makeTestQueryClient();
    const outbound = {
      protocol: 'vless',
      tag: 'drive-out',
      settings: {
        address: 'example.com',
        port: 443,
        id: 'c9f0c2d0-0000-4000-8000-000000000000',
        encryption: 'mlkem768x25519plus.native.0rtt.key',
      },
      streamSettings: {
        network: 'xdrive',
        security: 'none',
        xdriveSettings: {
          service: 'Google Drive',
          remoteFolder: 'xray-tunnel',
          secrets: ['id', 'secret', 'token'],
        },
      },
    };
    const tree = (open: boolean) => (
      <QueryClientProvider client={queryClient}>
        <ThemeProvider>
          <OutboundFormModal
            open={open}
            outbound={outbound}
            existingTags={[]}
            onClose={() => {}}
            onConfirm={onConfirm}
          />
        </ThemeProvider>
      </QueryClientProvider>
    );
    const { rerender } = render(tree(false));
    rerender(tree(true));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    expect((screen.getByLabelText('Client ID') as HTMLInputElement).value).toBe('id');
    const ok = document.querySelector('.ant-modal-footer .ant-btn-primary') as HTMLElement;
    await act(async () => {
      fireEvent.click(ok);
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    expect(onConfirm).toHaveBeenCalledTimes(1);
    const payload = onConfirm.mock.calls[0][0] as { streamSettings: Record<string, unknown> };
    expect(payload.streamSettings.xdriveSettings).toMatchObject({
      service: 'google-drive',
      secrets: ['id', 'secret', 'token'],
    });
  });
});

// xray-core 26.10.31 (#7231): every S3 key needs a registered field or the editor drops it on save.
describe('OutboundFormModal XDRIVE S3 storage', () => {
  it('opens and saves a stored S3 outbound unchanged', async () => {
    const onConfirm = vi.fn();
    const queryClient = makeTestQueryClient();
    const xdriveSettings = {
      service: 's3',
      remoteFolder: 'xdrive',
      secrets: ['AKID', 'SECRET', 'TOKEN'],
      s3: {
        endpoint: 'https://storage.yandexcloud.net',
        region: 'ru-central1',
        bucket: 'example-bucket',
        pathStyle: false,
      },
    };
    const outbound = {
      protocol: 'vless',
      tag: 's3-out',
      settings: {
        address: 'example.com',
        port: 443,
        id: 'c9f0c2d0-0000-4000-8000-000000000000',
        encryption: 'mlkem768x25519plus.native.0rtt.key',
      },
      streamSettings: { network: 'xdrive', security: 'none', xdriveSettings },
    };
    const tree = (open: boolean) => (
      <QueryClientProvider client={queryClient}>
        <ThemeProvider>
          <OutboundFormModal
            open={open}
            outbound={outbound}
            existingTags={[]}
            onClose={() => {}}
            onConfirm={onConfirm}
          />
        </ThemeProvider>
      </QueryClientProvider>
    );
    const { rerender } = render(tree(false));
    rerender(tree(true));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    expect((screen.getByLabelText('Bucket') as HTMLInputElement).value).toBe('example-bucket');
    expect((screen.getByLabelText('Access key ID') as HTMLInputElement).value).toBe('AKID');
    const ok = document.querySelector('.ant-modal-footer .ant-btn-primary') as HTMLElement;
    await act(async () => {
      fireEvent.click(ok);
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    expect(onConfirm).toHaveBeenCalledTimes(1);
    const payload = onConfirm.mock.calls[0][0] as { streamSettings: Record<string, unknown> };
    expect(payload.streamSettings.xdriveSettings).toMatchObject(xdriveSettings);
  });
});

// xray-core 26.10.10 dials the XDRIVE storage API with the outbound's tlsSettings (SNI,
// uTLS fingerprint), so switching a TLS outbound to XDRIVE must keep them.
describe('OutboundFormModal XDRIVE TLS', () => {
  it('keeps TLS when a TLS outbound moves to XDRIVE', async () => {
    const onConfirm = vi.fn();
    const queryClient = makeTestQueryClient();
    const outbound = {
      protocol: 'vless',
      tag: 'drive-out',
      settings: {
        address: 'www.google.com',
        port: 443,
        id: 'c9f0c2d0-0000-4000-8000-000000000000',
        encryption: 'none',
      },
      streamSettings: {
        network: 'tcp',
        security: 'tls',
        tlsSettings: { serverName: 'www.google.com', fingerprint: 'chrome' },
      },
    };
    const tree = (open: boolean) => (
      <QueryClientProvider client={queryClient}>
        <ThemeProvider>
          <OutboundFormModal
            open={open}
            outbound={outbound}
            existingTags={[]}
            onClose={() => {}}
            onConfirm={onConfirm}
          />
        </ThemeProvider>
      </QueryClientProvider>
    );
    const { rerender } = render(tree(false));
    rerender(tree(true));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    chooseOptionByLabel('Transmission', 'XDRIVE');
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
    expect((screen.getByRole('radio', { name: 'TLS' }) as HTMLInputElement).checked).toBe(true);
    for (const [label, value] of [
      ['Remote folder', 'xray-tunnel'],
      ['Client ID', 'id.apps.googleusercontent.com'],
      ['Client secret', 'client-secret'],
      ['Refresh token', 'refresh-token'],
    ]) {
      fireEvent.change(screen.getByLabelText(label), { target: { value } });
    }
    const ok = document.querySelector('.ant-modal-footer .ant-btn-primary') as HTMLElement;
    await act(async () => {
      fireEvent.click(ok);
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    expect(onConfirm).toHaveBeenCalledTimes(1);
    const payload = onConfirm.mock.calls[0][0] as { streamSettings: Record<string, unknown> };
    expect(payload.streamSettings).toMatchObject({
      network: 'xdrive',
      security: 'tls',
      tlsSettings: { serverName: 'www.google.com', fingerprint: 'chrome' },
    });
  });
});

describe('OutboundFormModal UDP hop', () => {
  // xray-core 26.9.9 ignores quicParams.udpHop; a client hops only through the udphop
  // mask, so the editor must lift the dead key and keep every mask field on save.
  it('saves a legacy quicParams.udpHop hysteria outbound as a udphop mask', async () => {
    const onConfirm = vi.fn();
    const queryClient = makeTestQueryClient();
    const outbound = {
      protocol: 'hysteria',
      tag: 'hy-out',
      settings: { address: 'hy.example.com', port: 443, version: 2 },
      streamSettings: {
        network: 'hysteria',
        security: 'tls',
        hysteriaSettings: { version: 2, auth: 'a', udpIdleTimeout: 60 },
        tlsSettings: { serverName: 'hy.example.com', alpn: ['h3'] },
        finalmask: {
          udp: [{ type: 'salamander', settings: { password: 'p' } }],
          quicParams: { congestion: 'bbr', udpHop: { ports: '20000-30000', interval: '5-10' } },
        },
      },
    };
    const tree = (open: boolean) => (
      <QueryClientProvider client={queryClient}>
        <ThemeProvider>
          <OutboundFormModal
            open={open}
            outbound={outbound}
            existingTags={[]}
            onClose={() => {}}
            onConfirm={onConfirm}
          />
        </ThemeProvider>
      </QueryClientProvider>
    );
    const { rerender } = render(tree(false));
    rerender(tree(true));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    const ok = document.querySelector('.ant-modal-footer .ant-btn-primary') as HTMLElement;
    await act(async () => {
      fireEvent.click(ok);
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    expect(onConfirm).toHaveBeenCalledTimes(1);
    const payload = onConfirm.mock.calls[0][0] as {
      streamSettings: { finalmask: { udp: unknown[]; quicParams?: Record<string, unknown> } };
    };
    expect(payload.streamSettings.finalmask.udp).toEqual([
      { type: 'salamander', settings: { password: 'p' } },
      {
        type: 'udphop',
        settings: { mode: 'intervalRemote', remotePorts: '20000-30000', interval: '5-10' },
      },
    ]);
    expect(payload.streamSettings.finalmask.quicParams?.udpHop).toBeUndefined();
    expect(payload.streamSettings.finalmask.quicParams?.congestion).toBe('bbr');
  });
});

describe('OutboundFormModal finalmask variables', () => {
  function xhttpOutbound(finalmask: Record<string, unknown>) {
    return {
      protocol: 'vless',
      tag: 'masked',
      settings: {
        address: 'example.com',
        port: 443,
        id: 'c9f0c2d0-0000-4000-8000-000000000000',
        encryption: 'none',
      },
      streamSettings: {
        network: 'xhttp',
        security: 'none',
        xhttpSettings: { path: '/', mode: 'auto' },
        finalmask,
      },
    };
  }

  async function saveFinalmask(
    finalmask: Record<string, unknown>,
    edit: () => void = () => {},
  ): Promise<Record<string, unknown>> {
    const onConfirm = vi.fn();
    const queryClient = makeTestQueryClient();
    const tree = (open: boolean) => (
      <QueryClientProvider client={queryClient}>
        <ThemeProvider>
          <OutboundFormModal
            open={open}
            outbound={xhttpOutbound(finalmask)}
            existingTags={[]}
            onClose={() => {}}
            onConfirm={onConfirm}
          />
        </ThemeProvider>
      </QueryClientProvider>
    );
    const { rerender } = render(tree(false));
    rerender(tree(true));
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
    edit();
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });

    const ok = document.querySelector('.ant-modal-footer .ant-btn-primary') as HTMLElement;
    await act(async () => {
      fireEvent.click(ok);
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(onConfirm).toHaveBeenCalledTimes(1);
    return (
      onConfirm.mock.calls[0][0] as { streamSettings: { finalmask: Record<string, unknown> } }
    ).streamSettings.finalmask;
  }

  function typeInto(label: string, value: string) {
    const input = formItemByLabel(label)?.querySelector('input, textarea');
    if (!input) throw new Error(`${label} input not found`);
    fireEvent.change(input, { target: { value } });
  }

  // xray-core 26.6 header-custom variables, error replies and standalone UDP headers, plus
  // the sudoku UDP mask; the same fixture is built by Go's TestGoldenStreamFixturesBuildInXray.
  it('keeps every header-custom variable, sudoku UDP mask and noise reset range on save', async () => {
    const fixture = (await import('./golden/fixtures/finalmask/header-custom-variables.json'))
      .default as Record<string, unknown>;

    expect(await saveFinalmask(structuredClone(fixture))).toEqual(fixture);
  });

  // The core rejects an item carrying two kinds ("exactly one item kind must be set").
  it('drops the bytes of an item switched to reuse a variable', async () => {
    const finalmask = await saveFinalmask(
      {
        udp: [
          {
            type: 'header-custom',
            settings: { client: [{ type: 'array', rand: 4, randRange: '0-255' }], server: [] },
          },
        ],
      },
      () => {
        chooseOptionByLabel('Kind', 'Reuse variable');
        typeInto('Reuse', 'nonce');
      },
    );

    expect(finalmask.udp).toEqual([
      { type: 'header-custom', settings: { client: [{ reuse: 'nonce' }], server: [] } },
    ]);
  });

  // A string transform fails the whole core config, so half-typed JSON must never be saved.
  it.each([
    ['{"op": "be16", "args": [{"u64": 7}]}', [{ transform: { op: 'be16', args: [{ u64: 7 }] } }]],
    ['{"op": "be16"', [{}]],
  ])('saves the typed transform %s only once it parses', async (typed, client) => {
    const finalmask = await saveFinalmask(
      {
        udp: [
          { type: 'header-custom', settings: { client: [{ type: 'array', rand: 4 }], server: [] } },
        ],
      },
      () => {
        chooseOptionByLabel('Kind', 'Transform');
        typeInto('Transform', typed);
      },
    );

    expect(finalmask.udp).toEqual([{ type: 'header-custom', settings: { client, server: [] } }]);
  });

  // xray-core 26.10.17 gives noise a Lua `script` and xdns a DoH resolver with its own
  // worker count, TLS and QUIC settings; the mask editor only keeps keys it registers.
  it('keeps a noise script and the DoH settings of an xdns resolver on save', async () => {
    const fixture = {
      tcp: [],
      udp: [
        { type: 'noise', settings: { reset: 0, script: 'noise.lua' } },
        {
          type: 'xdns',
          settings: {
            domains: [{ names: ['t.example.com'] }],
            resolvers: [
              {
                addrs: ['https://dns.example.com/dns-query'],
                worker: 8,
                tlsConfig: { serverName: 'dns.example.com', fingerprint: 'chrome' },
                quicConfig: { congestion: 'bbr', maxIdleTimeout: 30 },
              },
            ],
          },
        },
      ],
    };

    expect(await saveFinalmask(structuredClone(fixture))).toEqual(fixture);
  });

  it('saves a noise reset typed as a range', async () => {
    const finalmask = await saveFinalmask(
      { udp: [{ type: 'noise', settings: { reset: 0, noise: [] } }] },
      () => typeInto('Reset', '60-120'),
    );

    expect(finalmask.udp).toEqual([{ type: 'noise', settings: { reset: '60-120', noise: [] } }]);
  });
});

describe('OutboundFormModal JSON tab', () => {
  const WIREGUARD_WITHOUT_TAG = {
    protocol: 'wireguard',
    settings: {
      secretKey: 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=',
      address: ['10.2.0.2/32'],
      peers: [
        {
          publicKey: 'BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB=',
          allowedIPs: ['0.0.0.0/0'],
          endpoint: '1.2.3.4:51820',
        },
      ],
    },
  };

  async function flushMicrotasks() {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  }

  function openModal(
    outbound: Record<string, unknown> | null = null,
    onConfirm = vi.fn(),
    extraProps: { openvpnEnabled?: boolean } = {},
  ) {
    const utils = renderWithProviders(
      <OutboundFormModal
        open
        outbound={outbound}
        existingTags={[]}
        onClose={() => {}}
        onConfirm={onConfirm}
        {...extraProps}
      />,
    );
    return { ...utils, onConfirm };
  }

  function clickTab(name: string) {
    fireEvent.click(screen.getByRole('tab', { name }));
  }

  function getJsonEditorView(): EditorView {
    const root = document.querySelector<HTMLElement>('.cm-editor');
    if (!root) throw new Error('CodeMirror editor not mounted');
    const view = EditorView.findFromDOM(root);
    if (!view) throw new Error('CodeMirror view missing');
    return view;
  }

  async function replaceJsonEditor(nextText: string) {
    const view = getJsonEditorView();
    await act(async () => {
      view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: nextText } });
    });
    await flushMicrotasks();
  }

  async function clickSubmit() {
    const ok = document.querySelector('.ant-modal-footer .ant-btn-primary') as HTMLElement;
    await act(async () => {
      fireEvent.click(ok);
    });
    await flushMicrotasks();
  }

  it('keeps unsupported JSON for repair and accepts mixed-case protocols', async () => {
    const { onConfirm } = openModal({ tag: 'keep', protocol: 'freedom' });
    clickTab('JSON');
    await flushMicrotasks();
    const invalid = JSON.stringify({ protocol: 'naive', tag: 'bad' });
    await replaceJsonEditor(invalid);
    await clickSubmit();
    expect(onConfirm).not.toHaveBeenCalled();
    clickTab('Basics');
    expect(screen.getByRole('tab', { name: 'JSON' }).getAttribute('aria-selected')).toBe('true');
    expect(getJsonEditorView().state.doc.toString()).toBe(invalid);
    await replaceJsonEditor(JSON.stringify({ protocol: 'Freedom' }));
    await clickSubmit();
    expect(onConfirm).toHaveBeenCalledWith(
      expect.objectContaining({ protocol: 'freedom', tag: 'keep' }),
    );
  });

  it.each([{ listenPort: -1 }, { s4: 33 }])(
    'blocks invalid AWG JSON %j until repaired',
    async (settings) => {
      const { onConfirm } = openModal();
      clickTab('JSON');
      await flushMicrotasks();
      const row = { tag: 'awg', protocol: 'amneziawg', settings };
      const invalid = JSON.stringify(row);
      await replaceJsonEditor(invalid);
      await clickSubmit();
      expect(onConfirm).not.toHaveBeenCalled();
      expect(getJsonEditorView().state.doc.toString()).toBe(invalid);
      expect(document.querySelector('.ant-message-error')?.textContent).toContain(
        Object.keys(settings)[0],
      );
      await replaceJsonEditor(JSON.stringify({ ...row, settings: { listenPort: 51820, s4: 32 } }));
      await clickSubmit();
      expect(onConfirm.mock.calls[0][0]).toMatchObject({
        protocol: 'amneziawg',
        settings: { listenPort: 51820, s4: 32 },
      });
    },
  );

  it('treats cleared optional AWG port and MTU as unset in Basics', async () => {
    const { onConfirm } = openModal({
      tag: 'awg',
      protocol: 'amneziawg',
      settings: { listenPort: 51820, mtu: 1380, address: ['10.0.0.2/32'] },
    });
    for (const value of ['51820', '1380']) {
      const input = screen.getByDisplayValue(value);
      fireEvent.change(input, { target: { value: '' } });
      fireEvent.blur(input);
    }
    await clickSubmit();
    expect(onConfirm).toHaveBeenCalledTimes(1);
    expect(onConfirm.mock.calls[0][0].settings.listenPort).toBeUndefined();
    expect(onConfirm.mock.calls[0][0].settings.mtu).toBeUndefined();
  });

  it('keeps an invalid saved AWG port visible across tabs and allows repair in Basics', async () => {
    const { onConfirm } = openModal({
      tag: 'legacy',
      protocol: 'amneziawg',
      settings: { listenPort: -1, address: ['10.0.0.2/32'] },
    });
    const port = () => screen.getByLabelText('Listen Port (optional)') as HTMLInputElement;
    expect(port().value).toBe('-1');
    await clickSubmit();
    expect(onConfirm).not.toHaveBeenCalled();
    clickTab('JSON');
    await flushMicrotasks();
    expect(JSON.parse(getJsonEditorView().state.doc.toString()).settings.listenPort).toBe(-1);
    clickTab('Basics');
    fireEvent.change(port(), { target: { value: '0' } });
    await clickSubmit();
    expect(onConfirm).toHaveBeenCalledTimes(1);
    const saved = onConfirm.mock.calls[0][0];
    expect(saved.protocol).toBe('amneziawg');
    expect(saved.settings.listenPort).toBeUndefined();
    expect(saved.settings.mtu).toBeUndefined();
  });

  it('includes an empty "tag" key first when opening the JSON tab in add mode', async () => {
    openModal();
    clickTab('JSON');
    await flushMicrotasks();

    const raw = getJsonEditorView().state.doc.toString();
    const parsed = JSON.parse(raw) as Record<string, unknown>;
    expect(parsed.tag).toBe('');
    expect(Object.keys(parsed)[0]).toBe('tag');
  });

  it('preserves a Basic-tab tag when pasting JSON without a "tag" key', async () => {
    const { onConfirm } = openModal();
    fireEvent.change(screen.getByLabelText('Tag'), { target: { value: 'proton-jp' } });

    clickTab('JSON');
    await flushMicrotasks();
    await replaceJsonEditor(JSON.stringify(WIREGUARD_WITHOUT_TAG, null, 2));
    await clickSubmit();

    expect(onConfirm).toHaveBeenCalledTimes(1);
    expect(onConfirm.mock.calls[0][0]).toMatchObject({
      tag: 'proton-jp',
      ...WIREGUARD_WITHOUT_TAG,
    });
  });

  it('preserves the Basics tag when switching back from JSON with an omitted "tag" key', async () => {
    openModal();
    fireEvent.change(screen.getByLabelText('Tag'), { target: { value: 'proton-jp' } });

    clickTab('JSON');
    await flushMicrotasks();
    await replaceJsonEditor(JSON.stringify(WIREGUARD_WITHOUT_TAG, null, 2));

    clickTab('Basics');
    await flushMicrotasks();

    expect(screen.getByRole('tab', { name: 'Basics' }).getAttribute('aria-selected')).toBe('true');
    expect((screen.getByLabelText('Tag') as HTMLInputElement).value).toBe('proton-jp');
    expect((screen.getByLabelText('Endpoint') as HTMLInputElement).value).toBe('1.2.3.4:51820');
  });

  it('preserves the existing tag in edit mode when pasting JSON without a "tag" key', async () => {
    const { onConfirm } = openModal({ tag: 'existing-wg', protocol: 'freedom', settings: {} });

    clickTab('JSON');
    await flushMicrotasks();
    await replaceJsonEditor(JSON.stringify(WIREGUARD_WITHOUT_TAG, null, 2));
    await clickSubmit();

    expect(onConfirm).toHaveBeenCalledTimes(1);
    expect(onConfirm.mock.calls[0][0]).toMatchObject({
      tag: 'existing-wg',
      ...WIREGUARD_WITHOUT_TAG,
    });
  });

  it('switches back to Basics and marks Tag required when submitting empty tag from JSON tab', async () => {
    const { onConfirm } = openModal();
    clickTab('JSON');
    await flushMicrotasks();
    await replaceJsonEditor(JSON.stringify({ tag: '', ...WIREGUARD_WITHOUT_TAG }, null, 2));

    await clickSubmit();

    expect(onConfirm).not.toHaveBeenCalled();
    expect(screen.getByRole('tab', { name: 'Basics' }).getAttribute('aria-selected')).toBe('true');
    const tagItem = formItemByLabel('Tag');
    expect(tagItem?.className).toContain('ant-form-item-has-error');
    expect(tagItem?.textContent).toContain('Tag is required');

    // Settings pasted in JSON remain intact so entering Tag in Basics completes creation.
    fireEvent.change(screen.getByLabelText('Tag'), { target: { value: 'proton-jp' } });
    await clickSubmit();

    expect(onConfirm).toHaveBeenCalledTimes(1);
    expect(onConfirm.mock.calls[0][0]).toMatchObject({
      tag: 'proton-jp',
      ...WIREGUARD_WITHOUT_TAG,
    });
  });

  it('respects an explicit empty "tag": "" in JSON instead of keeping an earlier Basic-tab tag', async () => {
    const { onConfirm } = openModal();
    fireEvent.change(screen.getByLabelText('Tag'), { target: { value: 'old-tag' } });

    clickTab('JSON');
    await flushMicrotasks();
    await replaceJsonEditor(
      JSON.stringify({ tag: '', protocol: 'freedom', settings: {} }, null, 2),
    );
    await clickSubmit();

    expect(onConfirm).not.toHaveBeenCalled();
    expect(screen.getByRole('tab', { name: 'Basics' }).getAttribute('aria-selected')).toBe('true');
    expect(formItemByLabel('Tag')?.className).toContain('ant-form-item-has-error');
  });

  it('does not overwrite an existing Basics tag when a JSON submit fails reserved-tag validation', async () => {
    const { onConfirm } = openModal();
    fireEvent.change(screen.getByLabelText('Tag'), { target: { value: 'proton-jp' } });

    clickTab('JSON');
    await flushMicrotasks();
    await replaceJsonEditor(JSON.stringify({ tag: '_bl_bad', ...WIREGUARD_WITHOUT_TAG }, null, 2));
    await clickSubmit();
    expect(onConfirm).not.toHaveBeenCalled();

    await replaceJsonEditor(JSON.stringify(WIREGUARD_WITHOUT_TAG, null, 2));
    await clickSubmit();

    expect(onConfirm).toHaveBeenCalledTimes(1);
    expect(onConfirm.mock.calls[0][0]).toMatchObject({
      tag: 'proton-jp',
      ...WIREGUARD_WITHOUT_TAG,
    });
  });
});
