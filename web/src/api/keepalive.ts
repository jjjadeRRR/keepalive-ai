import { fetchApi } from './client';

export interface KeepaliveHTTPCheck {
  name: string;
  url: string;
  namespace: string;
  expect_body: string;
  max_latency_ms: number;
}

export interface KeepaliveConfig {
  kubernetes_instance_id: number;
  ssh_instance_id: number;
  namespaces: string[];
  http_checks: KeepaliveHTTPCheck[];
  interval_seconds: number;
  max_attempts: number;
  verification_successes: number;
}

export interface KeepaliveConnection {
  id: number;
  name: string;
  logical_name: string;
  type: string;
}

export interface KeepaliveWorker {
  id: string;
  name: string;
  provider: string;
  model?: string;
  reasoning?: string;
  status?: string;
  last_seen?: string;
  error?: string;
  task_id?: number;
}

export interface KeepaliveTask {
  id: number;
  incident_uuid?: string;
  scope?: string;
  status: string;
  attempts?: number;
  retry_start_attempt?: number;
  worker_id?: string;
  evidence?: unknown;
  result?: unknown;
  error?: string;
  created_at?: string;
  updated_at?: string;
  lease_until?: string | null;
  verified_at?: string | null;
  success_streak?: number;
}

export interface KeepaliveInventory {
  id: number;
  kind: string;
  namespace?: string;
  name: string;
  data?: unknown;
  updated_at?: string;
}

export interface KeepaliveActivity {
  id: number;
  task_id?: number;
  kind?: string;
  message: string;
  created_at?: string;
}

export interface KeepaliveMetrics {
  healthy_services?: number | null;
  unhealthy_services?: number | null;
  active_incidents?: number | null;
  resolved_incidents?: number | null;
  active_workers?: number | null;
  mttr_seconds?: number | null;
  estimated_uptime?: number | null;
}

export interface KeepaliveStatus {
  mode: string;
  config: KeepaliveConfig;
  inventory?: KeepaliveInventory[] | null;
  workers?: KeepaliveWorker[] | null;
  tasks?: KeepaliveTask[] | null;
  activity?: KeepaliveActivity[] | null;
  metrics?: KeepaliveMetrics | null;
}

export interface KeepaliveWorkerInput {
  name: string;
  provider: 'codex';
  model: string;
  reasoning: string;
}

export interface KeepaliveWorkerToken {
  id: string;
  token: string;
}

export type KeepaliveControl = 'start' | 'pause' | 'emergency_stop';

export const keepaliveApi = {
  status: (signal?: AbortSignal) => fetchApi<KeepaliveStatus>('/api/keepalive/status', { signal }),
  connections: (signal?: AbortSignal) => fetchApi<KeepaliveConnection[]>('/api/keepalive/connections', { signal }),
  configure: (config: KeepaliveConfig) => fetchApi<unknown>('/api/keepalive/config', {
    method: 'PUT', body: JSON.stringify(config),
  }),
  test: () => fetchApi<unknown>('/api/keepalive/test', { method: 'POST' }),
  control: (action: KeepaliveControl) => fetchApi<unknown>('/api/keepalive/control', {
    method: 'POST', body: JSON.stringify({ action }),
  }),
  createWorker: (worker: KeepaliveWorkerInput) => fetchApi<KeepaliveWorkerToken>('/api/keepalive/workers', {
    method: 'POST', body: JSON.stringify(worker),
  }),
  revokeWorker: (id: string) => fetchApi<unknown>(`/api/keepalive/workers/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  retryTask: (id: number) => fetchApi<unknown>(`/api/keepalive/tasks/${id}/retry`, { method: 'POST' }),
  cancelTask: (id: number) => fetchApi<unknown>(`/api/keepalive/tasks/${id}/cancel`, { method: 'POST' }),
};
