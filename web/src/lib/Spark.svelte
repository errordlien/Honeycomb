<script lang="ts">
  /** A small line over the last half hour, with the value under the pointer. */
  let { points, now, floor, format, label }: {
    /** Time in milliseconds and value, oldest first. */
    points: [number, number][];
    now: number;
    /** The top of the scale is at least this, so that idling doesn't look like a storm. */
    floor: number;
    format: (n: number) => string;
    label: string;
  } = $props();

  const span = 30 * 60 * 1000;
  const W = 120;
  const H = 28;
  // Longer without a reading than this and the line breaks.
  const gap = 90 * 1000;

  let hover = $state<number | null>(null);
  let top = $derived(points.reduce((m, p) => Math.max(m, p[1]), floor) * 1.08);
  let x = $derived((t: number) => Math.max(0, W - ((now - t) / span) * W));
  let y = $derived((v: number) => H - 1 - (v / top) * (H - 2));

  let runs = $derived.by(() => {
    const out: [number, number][][] = [];
    for (const p of points) {
      const last = out.at(-1);
      if (last && p[0] - last.at(-1)![0] < gap) last.push(p);
      else out.push([p]);
    }
    return out.filter((r) => r.length > 1);
  });
  let line = $derived(runs.map((r) => 'M' + r.map((p) => `${x(p[0]).toFixed(1)},${y(p[1]).toFixed(1)}`).join('L')).join(''));
  let area = $derived(
    runs.map((r) => `M${x(r[0][0]).toFixed(1)},${H}L` + r.map((p) => `${x(p[0]).toFixed(1)},${y(p[1]).toFixed(1)}`).join('L') + `L${x(r.at(-1)![0]).toFixed(1)},${H}Z`).join(''),
  );
  let peak = $derived(points.reduce((m, p) => Math.max(m, p[1]), 0));
  let at = $derived.by(() => {
    if (hover === null || !points.length) return null;
    const t = now - (1 - hover) * span;
    return points.reduce((a, b) => (Math.abs(b[0] - t) < Math.abs(a[0] - t) ? b : a));
  });

  function move(e: PointerEvent) {
    const r = (e.currentTarget as HTMLElement).getBoundingClientRect();
    hover = (e.clientX - r.left) / r.width;
  }
</script>

<div class="spark" role="img" aria-label={`${label} over the last 30 minutes, at most ${format(peak)}`} onpointermove={move} onpointerdown={move} onpointerleave={() => (hover = null)}>
  <svg viewBox={`0 0 ${W} ${H}`} preserveAspectRatio="none" aria-hidden="true">
    <line x1="0" x2={W} y1={H - 0.5} y2={H - 0.5} class="base" />
    <path d={area} class="area" />
    <path d={line} class="line" />
    {#if at}<line x1={x(at[0])} x2={x(at[0])} y1="0" y2={H} class="cross" />{/if}
  </svg>
  {#if at}
    <span class="tip" style:left={`${Math.min(85, Math.max(15, (x(at[0]) / W) * 100))}%`}>
      <strong>{format(at[1])}</strong> {new Date(at[0]).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' })}
    </span>
  {/if}
</div>

<style>
  .spark { position: relative; height: 28px; width: 100%; min-width: 70px; touch-action: pan-y; }
  svg { width: 100%; height: 100%; display: block; }
  path, line { vector-effect: non-scaling-stroke; }
  .line { fill: none; stroke: var(--chart); stroke-width: 1.5; stroke-linejoin: round; }
  .area { fill: var(--chart); opacity: 0.14; }
  .base { stroke: var(--line); stroke-width: 1; }
  .cross { stroke: var(--muted); stroke-width: 1; }
  .tip {
    position: absolute; bottom: calc(100% + 2px); transform: translateX(-50%); z-index: 2; pointer-events: none; white-space: nowrap;
    background: var(--ink); border: 1px solid var(--line); border-radius: 6px; padding: 2px 8px; font-size: 12px; color: var(--muted);
  }
  .tip strong { color: var(--text); }
</style>
