import { useState } from 'react';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it } from 'vitest';
import ToolFormSection from './ToolFormSection';
import type { ToolFormData, ToolSchema } from './toolFormTypes';
import type { SSHHostConfig } from '../../types';

const HOST_KEY = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHostPublicKey operator-supplied';
const BASTION_KEY = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIBastionPublicKey';
const legacyHost = { hostname: 'web-prod-1', address: '10.0.0.12', user: 'deploy', port: 2222 };
const schema: ToolSchema = { name: 'ssh', description: 'SSH', version: '1',
  settings_schema: { type: 'object', properties: {} }, functions: [] };
const noop = () => {};

function HostForm({ initial }: { initial: ToolFormData }) {
  const [form, setForm] = useState(initial);
  const [saved, setSaved] = useState('');
  return <>
    <ToolFormSection isCreating={false} formData={form} setFormData={setForm}
      updateSetting={(key, value) => setForm((current) => ({ ...current, settings: { ...current.settings, [key]: value } }))}
      toolTypes={[]} selectedType={{ id: 2, name: 'ssh', description: 'SSH', schema: {}, created_at: '', updated_at: '' }}
      selectedSchema={schema} editingToolId={1} sshKeys={[]} sshKeysLoading={false}
      showAddKey={false} setShowAddKey={noop} newKeyName="" setNewKeyName={noop}
      newKeyValue="" setNewKeyValue={noop} newKeyIsDefault={false} setNewKeyIsDefault={noop}
      onAddSSHKey={noop} onDeleteSSHKey={noop} onSetDefaultKey={noop} getDefaultKey={() => undefined}
      onSave={() => {
        const serialized = JSON.stringify(form);
        setSaved(serialized);
        setForm(JSON.parse(serialized));
      }} onCancel={noop} />
    <output aria-label="Saved tool settings">{saved}</output>
  </>;
}

function initialForm(host: SSHHostConfig = legacyHost): ToolFormData {
  return { tool_type_id: 2, name: 'Production SSH', enabled: true,
    settings: { ssh_hosts: [host],
      ssh_known_hosts_policy: 'strict' } };
}

afterEach(cleanup);

describe('SSH public host keys in the actual tool form', () => {
  it('saves host and bastion public keys and displays them after JSON roundtrip', () => {
    render(<HostForm initial={initialForm()} />);
    const hostKey = screen.getByLabelText('Host public key 1');
    expect(hostKey.getAttribute('type')).not.toBe('password');
    fireEvent.change(hostKey, { target: { value: HOST_KEY } });
    fireEvent.click(screen.getByRole('button', { name: 'Show advanced options for host 1' }));
    fireEvent.change(screen.getByLabelText('Bastion public key 1'), { target: { value: BASTION_KEY } });
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));

    const saved = JSON.parse(screen.getByLabelText('Saved tool settings').textContent ?? '{}');
    expect(saved.settings.ssh_hosts).toEqual([{ ...legacyHost, host_key: HOST_KEY, jumphost_host_key: BASTION_KEY }]);
    expect((screen.getByLabelText('Host public key 1') as HTMLTextAreaElement).value).toBe(HOST_KEY);
    expect((screen.getByLabelText('Bastion public key 1') as HTMLTextAreaElement).value).toBe(BASTION_KEY);
  });

  it('preserves existing pins when another host field is edited and saved', () => {
    render(<HostForm initial={initialForm({ ...legacyHost, host_key: HOST_KEY, jumphost_host_key: BASTION_KEY,
      jumphost_address: 'bastion.example.com' })} />);
    expect((screen.getByLabelText('Host public key 1') as HTMLTextAreaElement).value).toBe(HOST_KEY);
    fireEvent.change(screen.getByDisplayValue('web-prod-1'), { target: { value: 'web-prod-renamed' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));

    const saved = JSON.parse(screen.getByLabelText('Saved tool settings').textContent ?? '{}');
    expect(saved.settings.ssh_hosts[0]).toEqual({ ...legacyHost, hostname: 'web-prod-renamed',
      host_key: HOST_KEY, jumphost_host_key: BASTION_KEY, jumphost_address: 'bastion.example.com' });
  });

  it('does not add empty pin fields to an unchanged legacy host', () => {
    render(<HostForm initial={initialForm()} />);
    expect((screen.getByLabelText('Host public key 1') as HTMLTextAreaElement).value).toBe('');
    fireEvent.click(screen.getByRole('button', { name: 'Show advanced options for host 1' }));
    expect((screen.getByLabelText('Bastion public key 1') as HTMLTextAreaElement).value).toBe('');
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));

    const saved = JSON.parse(screen.getByLabelText('Saved tool settings').textContent ?? '{}');
    expect(saved.settings.ssh_hosts).toEqual([legacyHost]);
  });
});
