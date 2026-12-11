import { useEffect, useRef, useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { Link } from 'react-router-dom';
import { Copy, Pause, Play, Plus, RefreshCw, ShieldAlert, Trash2 } from 'lucide-react';
import { ApiError } from '../api/client';
import { keepaliveApi } from '../api/keepalive';
import type {
  KeepaliveConfig, KeepaliveConnection, KeepaliveControl, KeepaliveHTTPCheck,
  KeepaliveStatus, KeepaliveWorkerInput,
} from '../api/keepalive';
import PageHeader from '../components/PageHeader';
import LoadingSpinner from '../components/LoadingSpinner';
import ErrorMessage from '../components/ErrorMessage';
import EmptyState from '../components/shared/EmptyState';

const DEFAULT_CONFIG: KeepaliveConfig = {
  kubernetes_instance_id: 0, ssh_instance_id: 0, namespaces: [], http_checks: [],
  interval_seconds: 30, max_attempts: 3, verification_successes: 3,
};
const INPUT = 'w-full rounded-md border border-line bg-surface-2 px-3 py-2 text-sm text-fg';
const CELL = 'px-3 py-3 align-top text-sm';
const HEADER = 'px-3 py-2 text-xs font-medium text-fg-subtle';
const ROW_LIMIT = 50;

type ConfigForm = Omit<KeepaliveConfig, 'namespaces'> & { namespaceText: string };

function configForm(config: KeepaliveConfig): ConfigForm {
  return {
    ...DEFAULT_CONFIG, ...config,
    namespaceText: (config.namespaces ?? []).join(', '),
    http_checks: (config.http_checks ?? []).map((check) => ({
      name: check.name ?? '', url: check.url ?? '', namespace: check.namespace ?? '',
      expect_body: check.expect_body ?? '', max_latency_ms: check.max_latency_ms ?? 0,
    })),
  };
}

function errorText(error: unknown): string {
  return error instanceof Error ? error.message : 'The request failed. Please try again.';
}

function timestamp(value?: string): string {
  if (!value) return '—';
  const date = new Date(value);
  return Number.isNaN(date.getTime()) || date.getFullYear() < 2000 ? '—' : date.toLocaleString();
}

function boundedText(value: unknown): string {
  if (value == null || value === '') return '';
  const text = typeof value === 'string' ? value : JSON.stringify(value, null, 2);
  return text.length > 12000 ? `${text.slice(0, 12000)}\n… output truncated` : text;
}

function shellArg(value: string): string {
  return /^[a-zA-Z0-9_./:@+=-]+$/.test(value) ? value : `'${value.replace(/'/g, "'\\''")}'`;
}

function StateBadge({ value }: { value?: string }) {
  const state = value ?? 'unknown';
  const tone = ['running', 'busy', 'verifying'].includes(state)
    ? 'text-state-work bg-state-work/10'
    : ['online', 'resolved', 'healthy'].includes(state)
      ? 'text-state-ok bg-state-ok/10'
      : ['emergency_stopped', 'failed', 'offline', 'error'].includes(state)
        ? 'text-state-fail bg-state-fail/10'
        : 'text-fg-muted bg-surface-2';
  return <span className={`inline-flex rounded px-2 py-0.5 text-xs font-medium ${tone}`}>{state.replaceAll('_', ' ')}</span>;
}

function Section({ title, description, children }: { title: string; description?: string; children: ReactNode }) {
  return (
    <section className="space-y-3" aria-label={title}>
      <div>
        <h2 className="text-base font-semibold text-fg">{title}</h2>
        {description && <p className="mt-1 text-sm text-fg-muted">{description}</p>}
      </div>
      {children}
    </section>
  );
}

function Evidence({ title, value }: { title: string; value: unknown }) {
  const text = boundedText(value);
  if (!text) return null;
  return (
    <details className="mt-2">
      <summary className="cursor-pointer text-xs text-primary-600 dark:text-primary-400">{title}</summary>
      <pre className="mt-2 max-h-60 max-w-2xl overflow-auto whitespace-pre-wrap break-words rounded border border-line bg-surface-2 p-3 font-mono text-xs text-fg-muted">{text}</pre>
    </details>
  );
}

function validateConfig(form: ConfigForm): KeepaliveConfig {
  const namespaces = [...new Set(form.namespaceText.split(/[\s,]+/).filter(Boolean))];
  if (form.kubernetes_instance_id && namespaces.length === 0) {
    throw new Error('Add at least one allowed namespace for the Kubernetes connector.');
  }
  if (namespaces.some((ns) => ns.length > 63 || !/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/.test(ns))) {
    throw new Error('Use explicit Kubernetes namespace names, separated by commas. Wildcards are not allowed.');
  }
  if (!Number.isInteger(form.interval_seconds) || form.interval_seconds < 5) {
    throw new Error('The polling interval must be at least 5 seconds.');
  }
  if (!Number.isInteger(form.max_attempts) || form.max_attempts < 1
    || !Number.isInteger(form.verification_successes) || form.verification_successes < 1) {
    throw new Error('Recovery attempts and consecutive verification successes must be positive whole numbers.');
  }
  const names = new Set<string>();
  const http_checks = form.http_checks.map((check, index) => {
    const name = check.name.trim();
    if (!name || names.has(name)) throw new Error(`HTTP check ${index + 1} needs a unique name.`);
    names.add(name);
    let url: URL;
    try { url = new URL(check.url.trim()); } catch { throw new Error(`HTTP check ${index + 1} needs a valid HTTP or HTTPS URL.`); }
    if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password) {
      throw new Error(`HTTP check ${index + 1} must use HTTP or HTTPS without credentials in its URL.`);
    }
    const namespace = check.namespace.trim();
    if (form.kubernetes_instance_id && namespace && !namespaces.includes(namespace)) {
      throw new Error(`HTTP check ${index + 1} must use an allowed namespace.`);
    }
    if (!Number.isFinite(check.max_latency_ms) || check.max_latency_ms < 0) {
      throw new Error(`HTTP check ${index + 1} needs a non-negative latency limit.`);
    }
    return { ...check, name, url: check.url.trim(), namespace };
  });
  if (!form.kubernetes_instance_id && !form.ssh_instance_id && http_checks.length === 0) {
    throw new Error('Select an infrastructure connector or add an HTTP check before saving.');
  }
  return {
    kubernetes_instance_id: form.kubernetes_instance_id, ssh_instance_id: form.ssh_instance_id,
    namespaces, http_checks, interval_seconds: form.interval_seconds,
    max_attempts: form.max_attempts, verification_successes: form.verification_successes,
  };
}

export default function Keepalive() {
  const [status, setStatus] = useState<KeepaliveStatus | null>(null);
  const [loading, setLoading] = useState(true);
  const [pollError, setPollError] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [message, setMessage] = useState<string | null>(null);
  const [lastUpdated, setLastUpdated] = useState<string>();
  const [pollGeneration, setPollGeneration] = useState(0);
  const [connections, setConnections] = useState<KeepaliveConnection[]>([]);
  const [connectionsError, setConnectionsError] = useState<string | null>(null);
  const [connectionsGeneration, setConnectionsGeneration] = useState(0);
  const [draft, setDraft] = useState<ConfigForm>(() => configForm(DEFAULT_CONFIG));
  const [dirty, setDirty] = useState(false);
  const dirtyRef = useRef(false);
  const configGeneration = useRef(0);
  const [busy, setBusy] = useState<string | null>(null);
  const [emergencyBusy, setEmergencyBusy] = useState(false);
  const [testResult, setTestResult] = useState<unknown>();
  const [worker, setWorker] = useState<KeepaliveWorkerInput>({ name: '', provider: 'codex', model: '', reasoning: 'medium' });
  const [workerCommand, setWorkerCommand] = useState<string | null>(null);

  useEffect(() => {
    let stopped = false;
    let failures = 0;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const controller = new AbortController();
    const poll = async () => {
      const version = configGeneration.current;
      let authorized = true;
      try {
        const next = await keepaliveApi.status(controller.signal);
        if (stopped) return;
        setStatus(next);
        if (!dirtyRef.current && version === configGeneration.current) setDraft(configForm(next.config ?? DEFAULT_CONFIG));
        setLastUpdated(new Date().toISOString());
        setPollError(null);
        failures = 0;
      } catch (err) {
        if (stopped) return;
        authorized = !(err instanceof ApiError && err.status === 401);
        setPollError(errorText(err));
        failures += 1;
      } finally {
        if (!stopped) {
          setLoading(false);
          // Schedule only after completion: slow requests never overlap.
          if (authorized) timer = setTimeout(poll, Math.min(60000, 5000 * 2 ** Math.min(failures, 4)));
        }
      }
    };
    void poll();
    return () => { stopped = true; controller.abort(); clearTimeout(timer); };
  }, [pollGeneration]);

  useEffect(() => {
    const controller = new AbortController();
    keepaliveApi.connections(controller.signal).then((next) => {
      if (controller.signal.aborted) return;
      setConnections(next ?? []);
      setConnectionsError(null);
    }).catch((err: unknown) => {
      if (!controller.signal.aborted) setConnectionsError(errorText(err));
    });
    return () => controller.abort();
  }, [connectionsGeneration]);

  const editConfig = (changes: Partial<ConfigForm>) => {
    dirtyRef.current = true;
    setDirty(true);
    setDraft((previous) => ({ ...previous, ...changes }));
    setMessage(null);
    setTestResult(undefined);
  };

  const editCheck = (index: number, changes: Partial<KeepaliveHTTPCheck>) => {
    editConfig({ http_checks: draft.http_checks.map((check, i) => i === index ? { ...check, ...changes } : check) });
  };

  const saveConfig = async (event: FormEvent) => {
    event.preventDefault();
    setError(null);
    let config: KeepaliveConfig;
    try { config = validateConfig(draft); } catch (err) { setError(errorText(err)); return; }
    setBusy('save');
    configGeneration.current += 1;
    try {
      await keepaliveApi.configure(config);
      configGeneration.current += 1;
      dirtyRef.current = false;
      setDirty(false);
      setDraft(configForm(config));
      setStatus((previous) => previous ? { ...previous, config } : previous);
      setMessage('Configuration saved.');
    } catch (err) { setError(errorText(err)); } finally { setBusy(null); }
  };

  const runAction = async (key: string, operation: () => Promise<unknown>, success: string) => {
    setBusy(key);
    setError(null);
    setMessage(null);
    try { await operation(); setMessage(success); } catch (err) { setError(errorText(err)); } finally { setBusy(null); }
  };

  const control = async (action: KeepaliveControl) => {
    if (action !== 'emergency_stop') {
      await runAction(action, () => keepaliveApi.control(action), action === 'start' ? 'Autonomous mode start requested.' : 'Pause requested.');
      return;
    }
    setEmergencyBusy(true);
    setError(null);
    try {
      await keepaliveApi.control(action);
      setMessage('Emergency Stop accepted. New automatic changes are blocked; accepted remote operations may finish.');
    } catch (err) { setError(errorText(err)); } finally { setEmergencyBusy(false); }
  };

  const createWorker = async (event: FormEvent) => {
    event.preventDefault();
    if (!worker.name.trim()) { setError('Enter the worker name.'); return; }
    setBusy('worker');
    setError(null);
    try {
      const created = await keepaliveApi.createWorker({ ...worker, name: worker.name.trim(), model: worker.model.trim() });
      if (!created.token) throw new Error('The server did not return a worker token.');
      const args = ['keepalive worker connect', '--server', shellArg(window.location.origin), '--provider codex', '--token', shellArg(created.token)];
      if (worker.model.trim()) args.push('--model', shellArg(worker.model.trim()));
      if (worker.reasoning) args.push('--reasoning', shellArg(worker.reasoning));
      setWorkerCommand(args.join(' '));
      setMessage('Worker token created. Copy the command before hiding it.');
    } catch (err) { setError(errorText(err)); } finally { setBusy(null); }
  };

  const workers = status?.workers ?? [];
  const tasks = [...(status?.tasks ?? [])].sort((a, b) => b.id - a.id).slice(0, ROW_LIMIT);
  const inventory = (status?.inventory ?? []).slice(0, ROW_LIMIT);
  const activity = [...(status?.activity ?? [])].sort((a, b) => b.id - a.id).slice(0, ROW_LIMIT);
  const metrics = status?.metrics;
  const count = (value: number | null | undefined) => value == null ? '—' : value;
  const mode = status?.mode;
  const needsSave = dirty || !status;
  const pausedOrStopped = mode === 'paused' || mode === 'emergency_stopped';
  const connectorOptions = (type: 'kubernetes' | 'ssh', selected: number) => {
    const matches = connections.filter((connection) => connection.type.toLowerCase() === type);
    return <>
      <option value={0}>Not connected</option>
      {selected > 0 && !matches.some((connection) => connection.id === selected) && <option value={selected}>Saved connector #{selected} (unavailable)</option>}
      {matches.map((connection) => <option key={connection.id} value={connection.id}>{connection.name || connection.logical_name}</option>)}
    </>;
  };

  return (
    <div className="space-y-7">
      <PageHeader
        title="Autonomous mode"
        description="Connect infrastructure, add a Codex worker, and start discovery, monitoring and verified recovery."
        action={<>
          <button type="button" className="btn btn-primary" disabled={needsSave || !!busy || emergencyBusy || mode === 'running'} onClick={() => void control('start')}>
            <Play size={15} aria-hidden="true" />{busy === 'start' ? 'Starting…' : 'Start Autonomous Mode'}
          </button>
          <button type="button" className="btn btn-secondary" disabled={!status || !!busy || emergencyBusy || pausedOrStopped} onClick={() => void control('pause')}>
            <Pause size={15} aria-hidden="true" />{busy === 'pause' ? 'Pausing…' : 'Pause'}
          </button>
          <button type="button" className="btn btn-secondary border-state-fail/50 text-state-fail" disabled={emergencyBusy} onClick={() => void control('emergency_stop')}>
            <ShieldAlert size={15} aria-hidden="true" />{emergencyBusy ? 'Stopping…' : 'Emergency Stop'}
          </button>
        </>}
      />

      <div className="rounded-lg border border-line bg-surface px-4 py-3 text-sm text-fg-muted">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2"><span>Mode</span><StateBadge value={mode} /></div>
          <span className="text-xs text-fg-subtle">Status refreshes every 5 seconds · Last update {timestamp(lastUpdated)}</span>
        </div>
        <p className="mt-2">Emergency Stop blocks new automatic changes and cancels AI leases. Monitoring continues; already accepted remote operations may finish.</p>
      </div>

      {error && <div role="alert"><ErrorMessage message={error} /></div>}
      {message && <p role="status" className="rounded-lg border border-state-ok/30 bg-state-ok/10 px-4 py-3 text-sm text-fg">{message}</p>}
      {pollError && <div role="alert" className="space-y-2">
        <ErrorMessage message={`${pollError} Status may be stale. Retrying with backoff.`} />
        <button type="button" className="btn btn-secondary" onClick={() => setPollGeneration((value) => value + 1)}><RefreshCw size={14} aria-hidden="true" />Retry now</button>
      </div>}

      {loading ? <LoadingSpinner /> : !status ? <EmptyState title="Autonomous mode status is unavailable" description="Check the API connection. Emergency Stop remains available." /> : <>
        <Section title="Overview">
          <dl className="grid grid-cols-2 gap-3 lg:grid-cols-4">
            {[
              ['Healthy services', count(metrics?.healthy_services)],
              ['Unhealthy services', count(metrics?.unhealthy_services)],
              ['Active incidents', count(metrics?.active_incidents)],
              ['Resolved incidents', count(metrics?.resolved_incidents)],
              ['Active workers', count(metrics?.active_workers)],
              ['MTTR', metrics?.mttr_seconds == null ? '—' : `${metrics.mttr_seconds.toFixed(1)} s`],
              ['Estimated uptime', metrics?.estimated_uptime == null ? '—' : `${metrics.estimated_uptime.toFixed(2)}%`],
            ].map(([label, value]) => <div key={label} className="rounded-lg border border-line bg-surface px-4 py-3">
              <dt className="text-xs text-fg-subtle">{label}</dt><dd className="mt-1 text-xl font-semibold text-fg tabular-nums">{value}</dd>
            </div>)}
          </dl>
        </Section>

        <Section title="Infrastructure" description="Use existing connectors for credentials. Limit Kubernetes access to your team's namespaces.">
          <p className="text-sm"><Link to="/connectors" className="text-primary-600 hover:underline dark:text-primary-400">Manage connectors and credentials</Link></p>
          {connectionsError && <div role="alert" className="rounded border border-state-fail/40 p-3 text-sm">
            {connectionsError} <button type="button" className="ml-2 underline" onClick={() => setConnectionsGeneration((value) => value + 1)}>Retry connectors</button>
          </div>}
          <form aria-label="Infrastructure configuration" noValidate onSubmit={(event) => void saveConfig(event)} className="rounded-lg border border-line bg-surface p-4">
            <fieldset disabled={!!busy || emergencyBusy} className="space-y-4 disabled:opacity-70">
              <div className="grid gap-4 md:grid-cols-2">
                <label className="space-y-1 text-sm"> <span>Kubernetes connector</span>
                  <select className={INPUT} aria-label="Kubernetes connector" value={draft.kubernetes_instance_id} onChange={(event) => editConfig({ kubernetes_instance_id: Number(event.target.value) })}>{connectorOptions('kubernetes', draft.kubernetes_instance_id)}</select>
                </label>
                <label className="space-y-1 text-sm"><span>SSH connector</span>
                  <select className={INPUT} aria-label="SSH connector" value={draft.ssh_instance_id} onChange={(event) => editConfig({ ssh_instance_id: Number(event.target.value) })}>{connectorOptions('ssh', draft.ssh_instance_id)}</select>
                </label>
              </div>
              <label className="block space-y-1 text-sm"><span>Allowed namespaces</span>
                <input className={INPUT} aria-label="Allowed namespaces" value={draft.namespaceText} placeholder="team-app, team-data" onChange={(event) => editConfig({ namespaceText: event.target.value })} aria-describedby="namespace-help" />
              </label>
              <p id="namespace-help" className="text-xs text-fg-subtle">Required for Kubernetes. Explicit namespace names only, separated by commas. Initial discovery is evidence and may include unhealthy services.</p>
              <div className="grid gap-4 sm:grid-cols-3">
                <label className="space-y-1 text-sm"><span>Polling interval (seconds)</span>
                  <input aria-label="Polling interval (seconds)" className={INPUT} type="number" min={5} step={1} value={draft.interval_seconds} onChange={(event) => editConfig({ interval_seconds: Number(event.target.value) })} />
                </label>
                <label className="space-y-1 text-sm"><span>Maximum recovery attempts</span>
                  <input aria-label="Maximum recovery attempts" className={INPUT} type="number" min={1} step={1} value={draft.max_attempts} onChange={(event) => editConfig({ max_attempts: Number(event.target.value) })} />
                </label>
                <label className="space-y-1 text-sm"><span>Verification successes</span>
                  <input aria-label="Verification successes" className={INPUT} type="number" min={1} step={1} value={draft.verification_successes} onChange={(event) => editConfig({ verification_successes: Number(event.target.value) })} />
                </label>
              </div>
              <div className="space-y-3 border-t border-line pt-4">
                <div className="flex flex-wrap items-center justify-between gap-2"><h3 className="text-sm font-medium">Functional HTTP checks</h3>
                  <button type="button" className="btn btn-secondary" onClick={() => editConfig({ http_checks: [...draft.http_checks, { name: '', url: '', namespace: '', expect_body: '', max_latency_ms: 0 }] })}><Plus size={14} aria-hidden="true" />Add HTTP check</button>
                </div>
                <p className="text-xs text-fg-subtle">URLs must be reachable from the control plane. An empty body assertion checks HTTP success only; latency 0 disables the latency limit.</p>
                {draft.http_checks.length === 0 && <p className="text-sm text-fg-subtle">No HTTP checks configured. Add a functional check to verify user-visible recovery.</p>}
                {draft.http_checks.map((check, index) => <div key={index} className="space-y-3 rounded-md border border-line bg-surface-2 p-3">
                  <div className="flex items-center justify-between gap-2"><h4 className="text-xs font-medium">HTTP check {index + 1}</h4>
                    <button type="button" className="text-fg-subtle hover:text-state-fail" aria-label={`Remove HTTP check ${index + 1}`} onClick={() => editConfig({ http_checks: draft.http_checks.filter((_, i) => i !== index) })}><Trash2 size={15} /></button>
                  </div>
                  <div className="grid gap-3 md:grid-cols-2">
                    <label className="space-y-1 text-xs"><span>Name</span><input aria-label={`Check name ${index + 1}`} className={INPUT} value={check.name} onChange={(event) => editCheck(index, { name: event.target.value })} placeholder="checkout" /></label>
                    <label className="space-y-1 text-xs"><span>URL</span><input aria-label={`Check URL ${index + 1}`} className={INPUT} type="url" value={check.url} onChange={(event) => editCheck(index, { url: event.target.value })} placeholder="https://service.example/health" /></label>
                    <label className="space-y-1 text-xs"><span>Namespace (optional)</span><input aria-label={`Check namespace ${index + 1}`} className={INPUT} value={check.namespace} onChange={(event) => editCheck(index, { namespace: event.target.value })} placeholder="team-app" /></label>
                    <label className="space-y-1 text-xs"><span>Expected body text (optional)</span><input aria-label={`Expected body ${index + 1}`} className={INPUT} value={check.expect_body} onChange={(event) => editCheck(index, { expect_body: event.target.value })} placeholder="ready" /></label>
                    <label className="space-y-1 text-xs"><span>Maximum latency (ms)</span><input aria-label={`Maximum latency (ms) ${index + 1}`} className={INPUT} type="number" min={0} value={check.max_latency_ms} onChange={(event) => editCheck(index, { max_latency_ms: Number(event.target.value) })} /></label>
                  </div>
                </div>)}
              </div>
              <div className="flex flex-wrap items-center gap-3 border-t border-line pt-4">
                <button type="submit" className="btn btn-primary">{busy === 'save' ? 'Saving…' : 'Save configuration'}</button>
                <button type="button" className="btn btn-secondary" disabled={needsSave} onClick={() => void runAction('test', async () => setTestResult(await keepaliveApi.test()), 'Connection checks completed. Review the results below.')}>
                  {busy === 'test' ? 'Testing…' : 'Test connections'}
                </button>
                {dirty && <span className="text-xs text-state-need">Unsaved changes. Save before testing or starting.</span>}
              </div>
            </fieldset>
            {testResult !== undefined && <div className="mt-3"><Evidence title="Connection and access test results" value={testResult} /></div>}
          </form>
        </Section>

        <Section title="Workers" description="Each participant signs in with the official Codex CLI on their own worker. Their ChatGPT credentials stay on that machine.">
          <form aria-label="Create worker" onSubmit={(event) => void createWorker(event)} className="rounded-lg border border-line bg-surface p-4">
            <fieldset disabled={!!busy || emergencyBusy || !!workerCommand} className="grid items-end gap-3 md:grid-cols-2 xl:grid-cols-5">
              <label className="space-y-1 text-sm"><span>Worker name</span><input aria-label="Worker name" className={INPUT} value={worker.name} placeholder="Participant name" required onChange={(event) => setWorker({ ...worker, name: event.target.value })} /></label>
              <label className="space-y-1 text-sm"><span>Provider</span><select aria-label="Worker provider" className={INPUT} value="codex" onChange={() => {}}><option value="codex">OpenAI Codex</option></select></label>
              <label className="space-y-1 text-sm"><span>Model (optional)</span><input aria-label="Worker model" className={INPUT} value={worker.model} placeholder="CLI default" onChange={(event) => setWorker({ ...worker, model: event.target.value })} /></label>
              <label className="space-y-1 text-sm"><span>Reasoning</span><select aria-label="Worker reasoning" className={INPUT} value={worker.reasoning} onChange={(event) => setWorker({ ...worker, reasoning: event.target.value })}><option value="">CLI default</option><option value="low">Low</option><option value="medium">Medium</option><option value="high">High</option><option value="xhigh">Extra high (if supported)</option></select></label>
              <button type="submit" className="btn btn-primary">{busy === 'worker' ? 'Creating…' : 'Create worker token'}</button>
            </fieldset>
            <p className="mt-3 text-xs text-fg-subtle">Use a model and reasoning level supported by your installed official client. Quota information is unavailable unless the client reports it.</p>
          </form>
          {workerCommand && <div className="space-y-3 rounded-lg border border-state-need/40 bg-state-need/5 p-4">
            <p className="text-sm font-medium">Save this worker command now. The token is shown once.</p>
            <p className="text-xs text-fg-muted">First run <code className="font-mono">codex login</code> on the worker. Use the documented isolated worker environment and a server address reachable from that machine.</p>
            <label className="block space-y-1 text-xs"><span>Worker connection command</span><textarea aria-label="Worker connection command" className={`${INPUT} font-mono`} rows={3} readOnly value={workerCommand} autoComplete="off" spellCheck={false} /></label>
            <div className="flex gap-2">
              <button type="button" className="btn btn-secondary" onClick={() => {
                if (!navigator.clipboard?.writeText) { setError('Clipboard access is unavailable. Select and copy the command above.'); return; }
                void navigator.clipboard.writeText(workerCommand).then(() => setMessage('Worker command copied.')).catch(() => setError('Clipboard access failed. Select and copy the command above.'));
              }}><Copy size={14} aria-hidden="true" />Copy command</button>
              <button type="button" className="btn btn-secondary" onClick={() => { setWorkerCommand(null); setMessage(null); }}>Hide token</button>
            </div>
          </div>}
          {workers.length === 0 ? <EmptyState padding="py-8" title="No workers connected" description="Monitoring can run without AI. Connect a worker to investigate and repair incidents." /> : <div className="overflow-x-auto rounded-lg border border-line bg-surface">
            <table className="w-full text-left"><thead><tr className="border-b border-line">{['Worker', 'Model / reasoning', 'State', 'Task', 'Last heartbeat', ''].map((title, index) => <th key={index} className={HEADER} scope="col">{title}</th>)}</tr></thead>
              <tbody>{workers.map((row) => <tr key={row.id} className="border-b border-line last:border-0">
                <td className={CELL}><p className="font-medium">{row.name}</p><p className="text-xs text-fg-subtle">{row.provider}</p></td>
                <td className={CELL}>{row.model || 'CLI default'}<p className="text-xs text-fg-subtle">{row.reasoning || 'CLI default'}</p></td>
                <td className={CELL}><StateBadge value={row.status} />{row.error && <p className="mt-2 max-w-xs break-words text-xs text-state-fail">{row.error.slice(0, 1000)}</p>}</td>
                <td className={CELL}>{row.task_id ? <a href={`#task-${row.task_id}`} className="text-primary-600 hover:underline dark:text-primary-400">#{row.task_id}</a> : '—'}</td>
                <td className={`${CELL} text-xs text-fg-subtle`}>{timestamp(row.last_seen)}</td>
                <td className={CELL}><button type="button" className="btn btn-secondary" disabled={!!busy || emergencyBusy} onClick={() => void runAction(`revoke-${row.id}`, () => keepaliveApi.revokeWorker(row.id), `Worker ${row.name} token revoked.`)}>Revoke token</button></td>
              </tr>)}</tbody>
            </table>
          </div>}
        </Section>

        <Section title="Recovery tasks" description="Only independent verification can resolve an incident. Cancellation ends the AI lease; an accepted remote operation may still finish.">
          {tasks.length === 0 ? <EmptyState padding="py-8" title="No recovery tasks" description="Significant anomalies create incidents and recovery tasks automatically." /> : <div className="overflow-x-auto rounded-lg border border-line bg-surface">
            <table className="w-full text-left"><thead><tr className="border-b border-line">{['Incident / scope', 'State', 'Attempts / worker', 'Verification / evidence', ''].map((title, index) => <th key={index} className={HEADER} scope="col">{title}</th>)}</tr></thead>
              <tbody>{tasks.map((task) => <tr id={`task-${task.id}`} key={task.id} className="border-b border-line last:border-0">
                <td className={CELL}><p className="text-xs text-fg-subtle">Task #{task.id}</p>{task.incident_uuid ? <Link className="break-all text-primary-600 hover:underline dark:text-primary-400" to={`/incidents/${encodeURIComponent(task.incident_uuid)}`}>{task.incident_uuid}</Link> : <span>Incident pending</span>}<p className="mt-1 text-xs text-fg-muted">{task.scope || '—'}</p></td>
                <td className={CELL}><StateBadge value={task.status} /><p className="mt-2 text-xs text-fg-subtle">Updated {timestamp(task.updated_at)}</p></td>
                <td className={CELL}>{Math.max(0, (task.attempts ?? 0) - (task.retry_start_attempt ?? 0))} / {status.config?.max_attempts ?? '—'}<p className="mt-1 text-xs text-fg-subtle">Worker {task.worker_id ? `#${task.worker_id}` : 'unassigned'}</p></td>
                <td className={CELL}><p className="text-xs text-fg-muted">{task.verified_at ? `Verified ${timestamp(task.verified_at)}` : `${task.success_streak ?? 0} / ${status.config?.verification_successes ?? '—'} consecutive checks`}</p>
                  <Evidence title="Collected evidence" value={task.evidence} /><Evidence title="Agent result" value={task.result} />{task.error && <p className="mt-2 max-w-md break-words text-xs text-state-fail">{task.error.slice(0, 2000)}</p>}
                </td>
                <td className={CELL}>{['blocked', 'cancelled', 'failed'].includes(task.status) && <button type="button" aria-label={`Retry task ${task.id}`} className="btn btn-secondary mb-2" disabled={!!busy || emergencyBusy} onClick={() => void runAction(`retry-${task.id}`, () => keepaliveApi.retryTask(task.id), `Task #${task.id} queued for a fresh bounded investigation; history retained.`)}>Retry task</button>}{!['resolved', 'cancelled', 'canceled', 'failed'].includes(task.status) && <button type="button" aria-label={`Cancel task ${task.id}`} className="btn btn-secondary" disabled={!!busy || emergencyBusy} onClick={() => void runAction(`cancel-${task.id}`, () => keepaliveApi.cancelTask(task.id), `Task #${task.id} AI cancellation requested.`)}>Cancel task</button>}</td>
              </tr>)}</tbody>
            </table>
          </div>}
          {(status.tasks?.length ?? 0) > ROW_LIMIT && <p className="text-xs text-fg-subtle">Showing the latest {ROW_LIMIT} tasks. Incident details remain available in <Link to="/incidents" className="underline">Incidents</Link>.</p>}
        </Section>

        <Section title="Discovered inventory" description="The inventory records observed state within the configured access scope.">
          {inventory.length === 0 ? <EmptyState padding="py-8" title="No discovered resources yet" description="Save the infrastructure configuration and start autonomous mode." /> : <div className="max-h-96 overflow-auto rounded-lg border border-line bg-surface">
            <table className="w-full text-left"><thead><tr className="border-b border-line">{['Resource', 'Namespace', 'Observed', 'Details'].map((title) => <th key={title} className={HEADER} scope="col">{title}</th>)}</tr></thead>
              <tbody>{inventory.map((item) => <tr key={item.id} className="border-b border-line last:border-0"><td className={CELL}><p className="break-all">{item.name}</p><p className="text-xs text-fg-subtle">{item.kind}</p></td><td className={CELL}>{item.namespace || '—'}</td><td className={`${CELL} text-xs text-fg-subtle`}>{timestamp(item.updated_at)}</td><td className={CELL}><Evidence title="Observed data" value={item.data} /></td></tr>)}</tbody>
            </table>
          </div>}
          {(status.inventory?.length ?? 0) > ROW_LIMIT && <p className="text-xs text-fg-subtle">Showing {ROW_LIMIT} of {status.inventory?.length} resources.</p>}
        </Section>

        <Section title="Activity" description="Recent discovery, monitoring, command and recovery events.">
          {activity.length === 0 ? <EmptyState padding="py-8" title="No activity yet" /> : <div className="max-h-96 overflow-auto rounded-lg border border-line bg-surface">
            <table className="w-full text-left"><thead><tr className="border-b border-line">{['Time', 'Kind / task', 'Message'].map((title) => <th key={title} className={HEADER} scope="col">{title}</th>)}</tr></thead>
              <tbody>{activity.map((item) => <tr key={item.id} className="border-b border-line last:border-0"><td className={`${CELL} whitespace-nowrap text-xs text-fg-subtle`}>{timestamp(item.created_at)}</td><td className={CELL}><span className="text-xs">{item.kind || 'event'}</span>{!!item.task_id && <a className="mt-1 block text-xs text-primary-600 hover:underline dark:text-primary-400" href={`#task-${item.task_id}`}>Task #{item.task_id}</a>}</td><td className={`${CELL} max-w-2xl whitespace-pre-wrap break-words font-mono text-xs text-fg-muted`}>{item.message.slice(0, 4000)}</td></tr>)}</tbody>
            </table>
          </div>}
          {(status.activity?.length ?? 0) > ROW_LIMIT && <p className="text-xs text-fg-subtle">Showing the latest {ROW_LIMIT} events.</p>}
        </Section>
      </>}
    </div>
  );
}
