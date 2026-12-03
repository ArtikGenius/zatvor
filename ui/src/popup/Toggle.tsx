/** An on/off switch; the knob and colours come from aria-checked in CSS. */
export function Toggle({
  on,
  label,
  onClick,
  disabled,
  id,
}: {
  on: boolean;
  label: string;
  onClick: () => void;
  disabled?: boolean;
  id?: string;
}) {
  return (
    <button id={id} class="toggle" role="switch" aria-checked={on} aria-label={label} disabled={disabled} onClick={onClick}>
      <span class="toggle-knob" />
    </button>
  );
}
