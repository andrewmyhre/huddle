import { describe, it, expect } from 'vitest';
import { once } from './finish.js';

describe('once', () => {
  it('runs the shutdown once and keeps the first exit code', async () => {
    let runs = 0;
    const finish = once(async () => {
      runs += 1;
    });
    const first = finish(0);
    const second = finish(1);
    expect(await first).toBe(0);
    expect(await second).toBe(0);
    expect(runs).toBe(1);
  });

  it('makes a later caller wait until the shutdown has finished', async () => {
    let release: () => void = () => undefined;
    let flushed = false;
    const finish = once(
      () =>
        new Promise<void>((resolve) => {
          release = () => {
            flushed = true;
            resolve();
          };
        }),
    );
    void finish(0);
    let laterDone = false;
    const later = finish(1).then((code) => {
      laterDone = true;
      return code;
    });
    // Let every queued microtask and a timer run: the later caller must
    // still be waiting on the shutdown.
    await new Promise((r) => setTimeout(r, 10));
    expect(laterDone).toBe(false);
    release();
    expect(await later).toBe(0);
    expect(flushed).toBe(true);
  });
});
