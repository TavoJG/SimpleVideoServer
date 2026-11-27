const WEEK = 7 * 86400000;

export function createPlaybackHistory({ onStatus = () => {}, onSaved = () => {} } = {}) {
  let dbPromise, unavailable = false, stopped = false, running = false, timer, attempt = 0, notBefore = 0;
  const memory = new Map();
  const blocked = new Set();
  const status = count => onStatus({ pending: count, unavailable });
  const database = () => dbPromise ||= new Promise((resolve, reject) => {
    const request = indexedDB.open('video-library-playback', 1);
    request.onupgradeneeded = () => request.result.createObjectStore('pending', { keyPath: 'id' });
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error);
    request.onblocked = () => reject(new Error('Playback storage blocked'));
  });
  async function access(mode, action) {
    if (!unavailable) {
      try {
        const db = await database();
        return await new Promise((resolve, reject) => {
          const tx = db.transaction('pending', mode);
          let result;
          action(tx.objectStore('pending'), value => { result = value; });
          tx.oncomplete = () => resolve(result);
          tx.onerror = tx.onabort = () => reject(tx.error || new Error('Playback storage failed'));
        });
      } catch { unavailable = true; }
    }
    return action(null, () => {});
  }
  async function list() {
    return access('readonly', (store, done) => {
      if (!store) return [...memory.values()];
      const request = store.getAll(); request.onsuccess = () => done(request.result);
    });
  }
  async function remove(event) {
    await access('readwrite', store => {
      if (!store) { if (memory.get(event.id)?.played_at === event.played_at) memory.delete(event.id); return; }
      const req = store.get(event.id);
      req.onsuccess = () => { if (req.result?.played_at === event.played_at) store.delete(event.id); };
    });
    if (memory.get(event.id)?.played_at === event.played_at) memory.delete(event.id);
  }
  function schedule(delay) {
    clearTimeout(timer);
    if (!stopped) timer = setTimeout(flush, delay);
  }
  async function flush() {
    if (stopped || running) return;
    if (Date.now() < notBefore) { schedule(notBefore - Date.now()); return; }
    running = true;
    let retryDelay = 0;
    try {
      for (const event of await list()) {
        if (Date.parse(event.played_at) < Date.now() - WEEK) { await remove(event); continue; }
        if (blocked.has(event.id)) continue;
        const controller = new AbortController();
        const timeout = setTimeout(() => controller.abort(), 10000);
        try {
          const response = await fetch(`/api/videos/${event.id}/played`, {
            method: 'POST', headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ played_at: event.played_at }), signal: controller.signal,
          });
          if (response.ok) {
            const data = await response.json();
            onSaved(data); await remove(event); attempt = 0;
          } else if (response.status === 401 || response.status === 403) {
            blocked.add(event.id);
          } else if (response.status === 429 || response.status >= 500) {
            const header = response.headers?.get('Retry-After');
            retryDelay = Math.max(retryDelay, header ? (/^\d+$/.test(header) ? Number(header) * 1000 : Math.max(0, Date.parse(header) - Date.now())) : 0);
            retryDelay = Math.max(retryDelay || 0, 1000); break;
          } else { await remove(event); }
        } catch { retryDelay = Math.max(retryDelay, 1000); break; }
        finally { clearTimeout(timeout); }
      }
    } finally {
      running = false;
      const remaining = await list(); status(remaining.length);
      if (remaining.some(event => !blocked.has(event.id))) {
        const backoff = Math.min(60000, 1000 * 2 ** Math.min(attempt++, 6) * (1 + Math.random() * 0.2));
        notBefore = Date.now() + Math.max(retryDelay, backoff);
        schedule(notBefore - Date.now());
      }
    }
  }
  async function record(id, played_at = new Date().toISOString()) {
    const event = { id, played_at };
    if (!memory.has(id) || Date.parse(memory.get(id).played_at) < Date.parse(played_at)) memory.set(id, event); // Retain pending events if IndexedDB fails.
    await access('readwrite', store => {
      if (!store) return;
      const req = store.get(id);
      req.onsuccess = () => { if (!req.result || Date.parse(req.result.played_at) < Date.parse(played_at)) store.put(event); };
    });
    status((await list()).length); void flush();
  }
  function resume() { blocked.clear(); attempt = 0; void flush(); }
  function visibility() { if (document.visibilityState === 'visible') resume(); }
  window.addEventListener('online', resume);
  document.addEventListener('visibilitychange', visibility);
  return {
    record, resume,
    stop() { stopped = true; clearTimeout(timer); window.removeEventListener('online', resume); document.removeEventListener('visibilitychange', visibility); dbPromise?.then(db => db.close()).catch(() => {}); },
  };
}
