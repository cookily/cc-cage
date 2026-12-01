// Cage locks before it quits. When the backend does not answer, or cannot
// lock, the user is asked: only their own choice ever skips the lock.

// How long to wait for the backend before asking.
export const lockLimitMs = 10_000;

let mounted = null;

// QuitPrompt asks while it is on the page. ask(question, signal) resolves to
// "wait", "skip" or "stay" ({ kind: "slow", seconds }), and to "retry" or
// "stay" ({ kind: "failed", error }). An aborted signal takes the question
// back. Returns what ends this.
export function setQuitPrompt(ask) {
  mounted = ask;
  return () => { if (mounted === ask) mounted = null; };
}

// Resolves to undefined when promise takes longer than ms.
const within = (promise, ms) => new Promise((resolve) => {
  const timer = setTimeout(resolve, ms);
  promise.then((value) => { clearTimeout(timer); resolve(value); });
});

// Resolves to true once Cage may quit: it is locked, or the user chose not to
// lock it. False: the user stays. lock(signal) rejects when it fails; without
// a prompt on the page, so does this. Once the user stays, signal is aborted.
export async function lockBeforeQuit(lock, { ask = mounted, limit = lockLimitMs, now = () => Date.now() } = {}) {
  for (;;) {
    const request = new AbortController(), started = now();
    const locking = lock(request.signal).then(() => ({ locked: true }), (error) => ({ error }));
    let outcome;
    for (;;) {
      outcome = ask ? await within(locking, limit) : await locking;
      if (outcome) break;
      const question = new AbortController();
      const seconds = Math.round((now() - started) / 1000);
      const answer = await Promise.race([locking, ask({ kind: "slow", seconds }, question.signal)]);
      question.abort();
      if (answer === "skip") return true;
      if (answer === "stay") {
        request.abort();
        return false;
      }
      // Locked, or failed, while it was asked.
      if (answer !== "wait") { outcome = answer; break; }
    }
    if (outcome.locked) return true;
    // Another environment was chosen meanwhile: this quit is not about it.
    if (!ask || outcome.error?.code === "connection_changed") throw outcome.error;
    if (await ask({ kind: "failed", error: outcome.error }) !== "retry") return false;
  }
}
