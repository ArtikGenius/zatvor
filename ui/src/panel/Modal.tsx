import type { ComponentChildren } from "preact";
import { useEffect, useRef } from "preact/hooks";

/** A modal dialog (focus kept inside, Escape closes) shown while `open`. */
export function Modal({
  id,
  open,
  labelledBy,
  onClose,
  children,
  onDrop,
  onDragOver,
  onDragLeave,
  className,
}: {
  id: string;
  open: boolean;
  labelledBy: string;
  onClose: () => void;
  children: ComponentChildren;
  onDrop?: (e: DragEvent) => void;
  onDragOver?: (e: DragEvent) => void;
  onDragLeave?: () => void;
  className?: string;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const d = ref.current;
    if (!d) return;
    if (open && !d.open) d.showModal();
    if (!open && d.open) d.close();
  }, [open]);
  return (
    <dialog
      ref={ref}
      id={id}
      class={`modal ${className ?? ""}`}
      aria-labelledby={labelledBy}
      onClose={onClose}
      onDrop={onDrop}
      onDragOver={onDragOver}
      onDragLeave={onDragLeave}
    >
      {open && children}
    </dialog>
  );
}
