import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createPlaybackReports } from './playbackReports';

describe('playback diagnostic reports', () => {
  let player;
  let active;
  let reports;
  let send;

  function observe(type, target = player) {
    reports.observe({ type, target });
  }

  function sent() {
    return send.mock.calls.map(([, options]) => JSON.parse(options.body));
  }

  beforeEach(() => {
    vi.useFakeTimers();
    player = { dataset: { videoId: '4' }, paused: true, readyState: 0, networkState: 2, currentTime: 0, duration: NaN };
    active = player;
    reports = createPlaybackReports(element => element === active);
    send = vi.fn().mockResolvedValue({ status: 204 });
    vi.stubGlobal('fetch', send);
  });

  afterEach(() => {
    reports.reset();
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it('reports a decode error once and permits a new report after reset', () => {
    player.error = { code: 1 };
    observe('error');
    expect(send).not.toHaveBeenCalled();
    player.error = { code: 3 };
    observe('error');
    observe('error');
    expect(send).toHaveBeenCalledOnce();
    expect(send).toHaveBeenCalledWith('/api/videos/4/playback-report', expect.objectContaining({
      method: 'POST', keepalive: true, credentials: 'same-origin',
    }));
    expect(sent()[0]).toMatchObject({ event: 'media_error', error_code: 3, duration_seconds: null });
    reports.reset();
    observe('error');
    expect(sent()[1].attempt_id).not.toBe(sent()[0].attempt_id);
  });

  it('distinguishes long startup, seek, and buffering waits in the same attempt', () => {
    observe('waiting');
    vi.advanceTimersByTime(10_000);
    expect(send).not.toHaveBeenCalled();
    player.paused = false;
    observe('play');
    vi.advanceTimersByTime(9999);
    expect(send).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1);
    observe('playing');
    player.seeking = true;
    observe('seeking');
    vi.advanceTimersByTime(5000);
    observe('waiting');
    vi.advanceTimersByTime(5000);
    player.seeking = false;
    observe('playing');
    observe('stalled');
    vi.advanceTimersByTime(10_000);
    observe('waiting');
    vi.advanceTimersByTime(10_000);
    expect(sent().map(report => report.event)).toEqual(['startup_timeout', 'seek_timeout', 'buffering_timeout']);
    expect(new Set(sent().map(report => report.attempt_id)).size).toBe(1);
    expect(sent().every(report => report.wait_ms >= 10_000)).toBe(true);
  });

  it('cancels resolved waits, pauses, resets and stops observing inactive players', () => {
    player.paused = false;
    observe('play');
    observe('playing');
    observe('waiting');
    observe('pause');
    observe('seeking');
    player.readyState = 3;
    observe('seeked');
    observe('waiting');
    reports.reset();
    observe('play');
    active = null;
    vi.advanceTimersByTime(10_000);
    observe('error');
    expect(send).not.toHaveBeenCalled();
  });
});
