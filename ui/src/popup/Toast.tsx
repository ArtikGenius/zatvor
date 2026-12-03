import { useEffect } from "preact/hooks";
import { store, type Notice } from "../store";

/** A short message (a check result or an action's error with what to do). */
export function Toast({ notice }: { notice?: Notice }) {
  useEffect(() => {
    if (!notice) return;
    const id = setTimeout(() => store.dismissNotice(notice.id), 7000);
    return () => clearTimeout(id);
  }, [notice?.id]);
  return (
    <div class={`toast${notice ? " toast-show" : ""}`} id="toast" role="status" aria-live="polite">
      {notice && (
        <>
          <div>{notice.text}</div>
          {notice.hint && <div class="muted">{notice.hint}</div>}
        </>
      )}
    </div>
  );
}
