import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { MemoryRouter } from 'react-router-dom';
import Keepalive from './Keepalive';

const config = {
  kubernetes_instance_id: 1,
  ssh_instance_id: 0,
  namespaces: ['team'],
  http_checks: [],
  interval_seconds: 30,
  max_attempts: 3,
  verification_successes: 3,
};

const initialStatus = {
  mode: 'paused', config, inventory: [], workers: [], tasks: [], activity: [], metrics: {},
};

let currentStatus: typeof initialStatus | Record<string, unknown>;
let requests: { path: string; method: string; body: unknown; headers: HeadersInit | undefined }[];
let statusHandler: (() => Promise<Response>) | undefined;

function json(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}

function renderPage() {
  return render(<MemoryRouter><Keepalive /></MemoryRouter>);
}

beforeEach(() => {
  currentStatus = structuredClone(initialStatus);
  requests = [];
  statusHandler = undefined;
  localStorage.setItem('aiops_auth_token', 'admin-token');
  vi.stubGlobal('fetch', vi.fn(async (url: string, init?: RequestInit) => {
    const path = new URL(url, 'http://localhost').pathname;
    const method = init?.method ?? 'GET';
    const body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined;
    requests.push({ path, method, body, headers: init?.headers });
    if (path === '/api/keepalive/status') return statusHandler ? statusHandler() : json(currentStatus);
    if (path === '/api/keepalive/connections') return json([
      { id: 1, name: 'Team cluster', logical_name: 'team-cluster', type: 'kubernetes' },
      { id: 2, name: 'Team SSH', logical_name: 'team-ssh', type: 'ssh' },
    ]);
    if (path === '/api/keepalive/workers' && method === 'POST') return json({ id: 'worker-7', token: 'one-time-worker-secret' });
    if (path === '/api/keepalive/config' && method === 'PUT') {
      currentStatus = { ...currentStatus, config: body };
      return json(body);
    }
    return json({ ok: true });
  }));
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  localStorage.clear();
});

describe('Keepalive autonomous mode', () => {
  it('requires an explicit Kubernetes namespace before saving', async () => {
    renderPage();
    const namespaces = await screen.findByLabelText('Allowed namespaces');
    fireEvent.change(namespaces, { target: { value: '' } });
    fireEvent.submit(screen.getByRole('form', { name: 'Infrastructure configuration' }));
    expect(await screen.findByRole('alert')).toHaveProperty('textContent', expect.stringMatching(/namespace/i));
    expect(requests.some((r) => r.method === 'PUT')).toBe(false);
    expect((screen.getByRole('button', { name: 'Start Autonomous Mode' }) as HTMLButtonElement).disabled).toBe(true);
  });

  it('prevents an infrastructure polling interval below five seconds', async () => {
    renderPage();
    fireEvent.change(await screen.findByLabelText('Polling interval (seconds)'), { target: { value: '4' } });
    fireEvent.submit(screen.getByRole('form', { name: 'Infrastructure configuration' }));
    expect(await screen.findByRole('alert')).toHaveProperty('textContent', expect.stringMatching(/at least 5 seconds/));
    expect(requests.some((r) => r.method === 'PUT')).toBe(false);
  });

  it('saves scoped connectors and functional check assertions with existing admin auth', async () => {
    renderPage();
    fireEvent.change(await screen.findByLabelText('Allowed namespaces'), { target: { value: 'team, team-api' } });
    fireEvent.change(screen.getByLabelText('SSH connector'), { target: { value: '2' } });
    fireEvent.click(screen.getByRole('button', { name: 'Add HTTP check' }));
    fireEvent.change(screen.getByLabelText('Check name 1'), { target: { value: 'checkout' } });
    fireEvent.change(screen.getByLabelText('Check URL 1'), { target: { value: 'https://checkout.example/health' } });
    fireEvent.change(screen.getByLabelText('Check namespace 1'), { target: { value: 'team-api' } });
    fireEvent.change(screen.getByLabelText('Expected body 1'), { target: { value: 'ready' } });
    fireEvent.change(screen.getByLabelText('Maximum latency (ms) 1'), { target: { value: '1500' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save configuration' }));
    await screen.findByText('Configuration saved.');
    const request = requests.find((r) => r.method === 'PUT');
    expect(request?.path).toBe('/api/keepalive/config');
    expect(new Headers(request?.headers).get('Authorization')).toBe('Bearer admin-token');
    expect(request?.body).toEqual({
      ...config, ssh_instance_id: 2, namespaces: ['team', 'team-api'],
      http_checks: [{ name: 'checkout', url: 'https://checkout.example/health', namespace: 'team-api', expect_body: 'ready', max_latency_ms: 1500 }],
    });
  });

  it('preserves unsaved configuration across status polls', async () => {
    vi.useFakeTimers();
    renderPage();
    await act(async () => {});
    fireEvent.change(screen.getByLabelText('Polling interval (seconds)'), { target: { value: '12' } });
    currentStatus = { ...initialStatus, config: { ...config, interval_seconds: 60 } };
    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    expect((screen.getByLabelText('Polling interval (seconds)') as HTMLInputElement).value).toBe('12');
    expect((screen.getByRole('button', { name: 'Test connections' }) as HTMLButtonElement).disabled).toBe(true);
    expect(requests.filter((r) => r.path.endsWith('/status'))).toHaveLength(2);
  });

  it('keeps emergency stop available with unsaved settings and explains remote operation limits', async () => {
    currentStatus = { ...initialStatus, mode: 'running' };
    renderPage();
    fireEvent.change(await screen.findByLabelText('Allowed namespaces'), { target: { value: 'edited' } });
    fireEvent.click(screen.getByRole('button', { name: 'Emergency Stop' }));
    await waitFor(() => expect(requests.find((r) => r.path.endsWith('/control'))?.body).toEqual({ action: 'emergency_stop' }));
    expect(screen.getByText(/Monitoring continues/)).toBeTruthy();
    expect(screen.getAllByText(/accepted remote operations may finish/i).length).toBeGreaterThan(0);
  });

  it('shows a worker token only after creation and lets the operator dismiss it', async () => {
    renderPage();
    fireEvent.change(await screen.findByLabelText('Worker name'), { target: { value: 'Alice' } });
    fireEvent.click(screen.getByRole('button', { name: 'Create worker token' }));
    const command = await screen.findByLabelText('Worker connection command');
    expect((command as HTMLTextAreaElement).value).toContain('keepalive worker connect --server');
    expect((command as HTMLTextAreaElement).value).toContain('--provider codex --token one-time-worker-secret');
    expect(requests.find((r) => r.path === '/api/keepalive/workers')?.body).toEqual({ name: 'Alice', provider: 'codex', model: '', reasoning: 'medium' });
    fireEvent.click(screen.getByRole('button', { name: 'Hide token' }));
    expect(screen.queryByLabelText('Worker connection command')).toBeNull();
    expect(document.body.textContent).not.toContain('one-time-worker-secret');
  });

  it('offers manual copying when clipboard access is unavailable', async () => {
    renderPage();
    fireEvent.change(await screen.findByLabelText('Worker name'), { target: { value: 'Alice' } });
    fireEvent.click(screen.getByRole('button', { name: 'Create worker token' }));
    await screen.findByLabelText('Worker connection command');
    fireEvent.click(screen.getByRole('button', { name: 'Copy command' }));
    expect(await screen.findByRole('alert')).toHaveProperty('textContent', expect.stringMatching(/copy the command/i));
  });

  it('links incidents and cancels the AI lease without claiming to stop accepted commands', async () => {
    currentStatus = {
      ...initialStatus,
      tasks: [{ id: 9, incident_uuid: 'incident-123', scope: 'team', status: 'running', attempts: 2, evidence: 'HTTP check failed', result: '', error: '', success_streak: 1 }],
    };
    renderPage();
    const incident = await screen.findByRole('link', { name: 'incident-123' });
    expect(incident.getAttribute('href')).toBe('/incidents/incident-123');
    fireEvent.click(screen.getByRole('button', { name: 'Cancel task 9' }));
    await waitFor(() => expect(requests.some((r) => r.path === '/api/keepalive/tasks/9/cancel' && r.method === 'POST')).toBe(true));
    expect(screen.getByText(/Cancellation ends the AI lease/)).toBeTruthy();
  });

  it('waits for pending status requests and backs off after an API failure', async () => {
    vi.useFakeTimers();
    let finish!: (response: Response) => void;
    statusHandler = () => new Promise((resolve) => { finish = resolve; });
    renderPage();
    await act(async () => { await vi.advanceTimersByTimeAsync(20000); });
    expect(requests.filter((r) => r.path.endsWith('/status'))).toHaveLength(1);
    await act(async () => { finish(json({ error: 'Unavailable' }, 503)); });
    statusHandler = undefined;
    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    expect(requests.filter((r) => r.path.endsWith('/status'))).toHaveLength(1);
    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    expect(requests.filter((r) => r.path.endsWith('/status'))).toHaveLength(2);
    expect(screen.getByLabelText('Allowed namespaces')).toBeTruthy();
  });
});

it('retries a blocked investigation without discarding its history', async () => {
  currentStatus = { ...initialStatus, tasks: [{ id: 21, status: 'blocked', scope: 'namespace:team', attempts: 3, retry_start_attempt: 0, error: 'Provider routing failed' }] };
  renderPage();
  fireEvent.click(await screen.findByRole('button', { name: 'Retry task 21' }));
  await waitFor(() => expect(requests.some((r) => r.path === '/api/keepalive/tasks/21/retry' && r.method === 'POST')).toBe(true));
});
