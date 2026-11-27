import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { IDBFactory } from 'fake-indexeddb';
import { createPlaybackHistory } from './playbackHistory';
const clients = [];
const settle = () => new Promise(resolve => setTimeout(resolve, 40));
const ok = () => ({ ok: true, json: async () => ({ category: 'Travel', last_reproduced: new Date().toISOString() }) });
function client(options) { const c = createPlaybackHistory(options); clients.push(c); return c; }
beforeEach(() => { vi.stubGlobal('indexedDB', new IDBFactory()); vi.stubGlobal('fetch', vi.fn(async () => ok())); });
afterEach(() => { clients.forEach(c => c.stop()); clients.length = 0; vi.unstubAllGlobals(); });
it('retains offline events across clients and removes only after acknowledgment', async () => {
  fetch.mockRejectedValue(new Error('offline'));
  const first = client(); await first.record(4); await settle(); first.stop();
  fetch.mockImplementation(async () => ok());
  const saved = vi.fn(), status = vi.fn(); const second = client({ onSaved: saved, onStatus: status });
  second.resume(); await settle(); expect(saved).toHaveBeenCalledOnce(); expect(status).toHaveBeenLastCalledWith({ pending: 0, unavailable: false });
  second.resume(); await settle(); expect(saved).toHaveBeenCalledOnce();
});
it('keeps a newer event queued when an older request is acknowledged', async () => {
  let release; fetch.mockImplementationOnce(() => new Promise(resolve => { release = resolve; }));
  const c = client(); await c.record(4, new Date(Date.now() - 1000).toISOString()); await settle();
  await c.record(4); release(ok()); await settle(); c.resume(); await vi.waitFor(() => expect(fetch).toHaveBeenCalledTimes(2), { timeout: 2000 });
  expect(fetch).toHaveBeenCalledTimes(2);
});
it('pauses forbidden events until access recovery', async () => {
  fetch.mockResolvedValue({ ok: false, status: 403 }); const c = client(); await c.record(4); await settle();
  expect(fetch).toHaveBeenCalledTimes(1); fetch.mockImplementation(async () => ok()); c.resume(); await settle(); expect(fetch).toHaveBeenCalledTimes(2);
});
it('expires old events and falls back when browser storage is unavailable', async () => {
  vi.stubGlobal('indexedDB', undefined); const status = vi.fn(); const c = client({ onStatus: status });
  await c.record(4, new Date(Date.now() - 8 * 86400000).toISOString()); await settle(); expect(fetch).not.toHaveBeenCalled();
  await c.record(4); await settle(); expect(fetch).toHaveBeenCalledOnce(); expect(status).toHaveBeenLastCalledWith({ pending: 0, unavailable: true });
});
it('coalesces duplicate pending video reports and retries a lost response', async () => {
  fetch.mockRejectedValue(new Error('lost response')); const c = client(); const latest = new Date().toISOString();
  await c.record(4, latest); await settle(); await c.record(4, new Date(Date.now() - 1000).toISOString()); await settle();
  fetch.mockImplementation(async () => ok()); c.resume(); await vi.waitFor(() => expect(fetch.mock.calls.at(-1)[0]).toBe(`/api/videos/4/played`), { timeout: 2000 }); await new Promise(resolve => setTimeout(resolve, 1300));
  expect(JSON.parse(fetch.mock.calls.at(-1)[1].body).played_at).toBe(latest);
});
it('honors Retry-After even when connectivity recovery triggers a flush', async () => {
  fetch.mockResolvedValueOnce({ ok: false, status: 429, headers: { get: () => '1' } }).mockImplementation(async () => ok());
  const c = client(); await c.record(4); await settle();
  c.resume(); await settle(); expect(fetch).toHaveBeenCalledTimes(1);
  await vi.waitFor(() => expect(fetch).toHaveBeenCalledTimes(2), { timeout: 2000 });
});
