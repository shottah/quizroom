/** Sends saves one at a time, in the order they were made. Changes made while one
 * is in flight wait per position, and only the latest of each is sent. A save that
 * fails is kept in `failed` (to retry) rather than dropped. */
export function saveQueue<V>(send: (position: number, value: V) => Promise<void>, onError: (e: unknown) => void = () => {}) {
  const pending = new Map<number, V>();
  const failed = new Map<number, V>();
  let running: Promise<void> | null = null;

  /** Sends everything queued so far (and anything queued meanwhile); resolves once the queue is empty. */
  function drain(): Promise<void> {
    if (running) return running;
    if (pending.size === 0) return Promise.resolve();
    // The first await keeps the loop from reaching its `finally` before
    // `running` is assigned, so only the loop that owns `running` clears it.
    let own: Promise<void> | undefined;
    own = (async () => {
      await Promise.resolve();
      try {
        for (;;) {
          const next = pending.entries().next();
          if (next.done) break;
          const [position, value] = next.value;
          pending.delete(position);
          try {
            await send(position, value);
            failed.delete(position);
          } catch (e) {
            failed.set(position, value);
            onError(e);
          }
        }
      } finally {
        if (running === own) running = null;
      }
    })();
    running = own;
    return own;
  }

  return {
    failed,
    /** Queues the latest state for a position; a newer change supersedes an earlier failure. */
    enqueue(position: number, value: V): Promise<void> {
      failed.delete(position);
      pending.set(position, value);
      return drain();
    },
    drain,
    /** Queues the failed saves again (unless a newer change is waiting). */
    retry(): Promise<void> {
      for (const [position, value] of failed) if (!pending.has(position)) pending.set(position, value);
      failed.clear();
      return drain();
    },
    /** Forgets everything (the server closed the sitting). */
    clear() {
      pending.clear();
      failed.clear();
    },
  };
}
