const timeoutMs = 10_000;

function measurement(value) {
  return Number.isFinite(value) && value >= 0 ? value : null;
}

export function createPlaybackReports(isActive) {
  let attempt;
  let pending;

  function cancelWait() {
    if (pending) clearTimeout(pending.timer);
    pending = undefined;
  }

  function reset() {
    cancelWait();
    attempt = undefined;
  }

  function report(player, event, errorCode, waitMs) {
    if (attempt.sent.has(event) || !isActive(player)) return;
    attempt.sent.add(event);
    const body = JSON.stringify({
      attempt_id: attempt.id,
      event,
      error_code: errorCode,
      wait_ms: waitMs,
      position_seconds: measurement(player.currentTime),
      duration_seconds: measurement(player.duration),
      ready_state: measurement(player.readyState),
      network_state: measurement(player.networkState),
    });
    void fetch(`/api/videos/${player.dataset.videoId}/playback-report`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      credentials: 'same-origin',
      keepalive: true,
      body,
    }).catch(() => {});
  }

  function watchWait(player, event) {
    if (pending?.event === event) return;
    cancelWait();
    if (attempt.sent.has(event)) return;
    const started = performance.now();
    pending = {
      event,
      started,
      timer: setTimeout(() => {
        pending = undefined;
        if (isActive(player) && !player.ended && !player.error &&
            (!player.paused || (event === 'seek_timeout' && player.seeking))) {
          report(player, event, null, Math.max(timeoutMs, Math.round(performance.now() - started)));
        }
      }, timeoutMs),
    };
  }

  function observe({ type, target: player }) {
    if (!isActive(player)) return;
    if (!attempt || attempt.player !== player) {
      reset();
      const id = Array.from(crypto.getRandomValues(new Uint8Array(16)), byte =>
        byte.toString(16).padStart(2, '0')).join('');
      attempt = { id, player, sent: new Set(), played: false };
    }
    switch (type) {
      case 'play':
        if (!attempt.played) watchWait(player, 'startup_timeout');
        break;
      case 'playing':
        attempt.played = true;
        cancelWait();
        break;
      case 'seeking':
        watchWait(player, 'seek_timeout');
        break;
      case 'seeked':
        if (pending?.event === 'seek_timeout' && (player.paused || player.readyState >= 3)) cancelWait();
        break;
      case 'canplay':
        if (!player.seeking && pending?.event !== 'startup_timeout') cancelWait();
        break;
      case 'waiting':
      case 'stalled':
        if (player.paused || player.ended || (type === 'stalled' && player.readyState >= 3)) break;
        if (player.seeking || pending?.event === 'seek_timeout') watchWait(player, 'seek_timeout');
        else watchWait(player, attempt.played ? 'buffering_timeout' : 'startup_timeout');
        break;
      case 'pause':
      case 'ended':
      case 'emptied':
        cancelWait();
        break;
      case 'error': {
        const code = player.error?.code;
        const waitMs = pending ? Math.round(performance.now() - pending.started) : null;
        cancelWait();
        if (code !== 1) report(player, 'media_error', [2, 3, 4].includes(code) ? code : null, waitMs);
        break;
      }
    }
  }

  return { observe, reset };
}
