import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

beforeEach(() => {
  vi.resetModules();
});

afterEach(() => {
  vi.unstubAllGlobals();
  localStorage.clear();
});

describe('fetchApi cancellation and availability', () => {
  it('keeps API availability unchanged when a request is aborted by its caller', async () => {
    vi.stubGlobal('fetch', (_url: string, init?: RequestInit) => new Promise((_resolve, reject) => {
      init?.signal?.addEventListener('abort', () => reject(new DOMException('Request cancelled', 'AbortError')), { once: true });
    }));
    const { fetchApi, subscribeApiAvailability } = await import('./client');
    const availability: boolean[] = [];
    const unsubscribe = subscribeApiAvailability((available) => availability.push(available));
    const controller = new AbortController();
    const request = fetchApi('/api/keepalive/status', { signal: controller.signal });
    controller.abort();

    await expect(request).rejects.toMatchObject({ name: 'AbortError' });
    expect(availability).toEqual([true]);
    unsubscribe();
  });

  it('continues reporting genuine network failures as API unavailable', async () => {
    vi.stubGlobal('fetch', () => Promise.reject(new TypeError('Network connection lost')));
    const { fetchApi, subscribeApiAvailability } = await import('./client');
    const availability: boolean[] = [];
    const unsubscribe = subscribeApiAvailability((available) => availability.push(available));

    await expect(fetchApi('/api/keepalive/status')).rejects.toMatchObject({ status: 0 });
    expect(availability).toEqual([true, false]);
    unsubscribe();
  });
});
