import { t } from "../i18n";
import type { Phase } from "../types";

export type Tone = "ok" | "busy" | "off" | "bad";

export function toneOf(phase: Phase): Tone {
  switch (phase) {
    case "connected":
      return "ok";
    case "connecting":
      return "busy";
    case "disconnected":
      return "off";
    default:
      return "bad";
  }
}

const LABEL: Record<Tone, string> = {
  ok: "iris.connected",
  busy: "iris.connecting",
  off: "iris.disconnected",
  bad: "iris.error",
};

/** The shutter: blades, the state ring and the exit country code. */
export function Iris({ tone, code }: { tone: Tone; code: string }) {
  return (
    <div class={`iris iris-${tone}`}>
      <svg width="112" height="112" viewBox="0 0 128 128" role="img" aria-label={t(LABEL[tone])}>
        <defs>
          <clipPath id="iris-clip">
            <circle cx="64" cy="64" r="56" />
          </clipPath>
        </defs>
        <circle class="iris-bg" cx="64" cy="64" r="56" />
        <g clip-path="url(#iris-clip)">
          <path
            class="iris-blades"
            d="M64.0 8.0L114.7 87.9M112.5 36.0L68.7 119.8M112.5 92.0L18.0 95.9M64.0 120.0L13.3 40.1M15.5 92.0L59.3 8.2M15.5 36.0L110.0 32.1"
          />
        </g>
        <circle class="iris-ring" cx="64" cy="64" r="56" />
        <circle class="iris-halo" cx="64" cy="64" r="61.5" />
      </svg>
      <div class="iris-code" aria-hidden="true">
        {code}
      </div>
    </div>
  );
}
