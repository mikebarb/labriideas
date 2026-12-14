// src/lib/debounce.ts
//
// Minimal trailing-edge debounce, shared so the search input has explicit
// flush/cancel semantics instead of a bare setTimeout in a component.
//
// "Trailing edge" means: the timer measures the gap SINCE the last call, and
// the function runs once that gap elapses. So a burst of keystrokes produces
// exactly one call, fired after the typist pauses.

export interface Debounced {
  /** Schedule the call, restarting the timer if one is already pending. */
  call: () => void;
  /** Run now, cancelling any pending call. Used for Enter. */
  flush: () => void;
  /** Drop any pending call without running it. */
  cancel: () => void;
  /** True while a call is scheduled. */
  isPending: () => boolean;
}

export function debounce(fn: () => void, waitMs: number): Debounced {
  let timer: ReturnType<typeof setTimeout> | null = null;

  const cancel = () => {
    if (timer !== null) {
      clearTimeout(timer);
      timer = null;
    }
  };

  // ─── Pass-through mode ───
  //
  // waitMs <= 0 DISABLES debouncing: the call runs synchronously, immediately.
  //
  // Deliberately NOT implemented as setTimeout(fn, 0). A zero-delay timer is
  // still a macrotask, which produces an awkward hybrid: one call per
  // keystroke (since each keystroke is its own task), except when several
  // input events share a task (paste, programmatic dispatch), where they
  // collapse into one. A pass-through has no such ambiguity — call means
  // called.
  //
  // isPending() returns false because nothing is ever scheduled, which makes
  // the Enter key's flush guard correctly no-op rather than firing a
  // redundant second search.
  if (waitMs <= 0) {
    return {
      call: () => fn(),
      flush: () => fn(),
      cancel: () => {},
      isPending: () => false,
    };
  }

  return {
    call: () => {
      cancel();
      timer = setTimeout(() => {
        timer = null;
        fn();
      }, waitMs);
    },
    flush: () => {
      cancel();
      fn();
    },
    cancel,
    isPending: () => timer !== null,
  };
}
