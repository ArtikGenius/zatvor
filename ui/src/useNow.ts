import { useEffect, useState } from "preact/hooks";

/** The time, re-read every `every` ms (half a minute by default) so durations, "next update" and countdowns move. */
export function useNow(every = 30_000): number {
  const [now, setNow] = useState(Date.now());
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), every);
    return () => clearInterval(id);
  }, [every]);
  return now;
}
