<script lang="ts">
  import { onMount } from 'svelte';
  import { bytes, get, type UsageInfo } from '../lib/api';

  let usage = $state<UsageInfo | null>(null);
  let error = $state('');
  let loading = $state(false);

  let cpu = $derived((usage?.services ?? []).reduce((n, s) => n + s.cpuPercent, 0));
  let mem = $derived((usage?.services ?? []).reduce((n, s) => n + s.memBytes, 0));
  let files = $derived((usage?.services ?? []).reduce((n, s) => n + s.fileBytes, 0));

  async function load() {
    loading = true;
    try {
      usage = await get<UsageInfo>('/api/usage');
      error = '';
    } catch (e) {
      error = (e as Error).message;
    } finally {
      loading = false;
    }
  }

  function pct(n: number) {
    return `${n < 10 ? n.toFixed(1) : Math.round(n)}%`;
  }

  onMount(() => {
    load();
    const t = setInterval(load, 15000);
    return () => clearInterval(t);
  });
</script>

<h1>Usage</h1>
<p class="muted">What each service uses right now. CPU is a share of one core, like <code>docker stats</code>: 200% means two cores are busy. Refreshes every 15 seconds.</p>

{#if error}<div class="notice bad">{error}</div>{/if}
{#if usage?.note}<div class="notice">{usage.note}</div>{/if}

{#if usage}
  <div class="tiles">
    <div class="card tile"><span class="muted">CPU</span><strong>{pct(cpu)}</strong></div>
    <div class="card tile"><span class="muted">Memory</span><strong>{bytes(mem)}</strong>{#if usage.memTotal}<span class="muted small">of {bytes(usage.memTotal)}</span>{/if}</div>
    <div class="card tile"><span class="muted">Data</span><strong>{bytes(files)}</strong><span class="muted small">{bytes(usage.mediaBytes)} of it uploads</span></div>
    <div class="card tile"><span class="muted">Disk free</span><strong>{bytes(usage.diskFree)}</strong>{#if usage.diskTotal}<span class="muted small">of {bytes(usage.diskTotal)}</span>{/if}</div>
  </div>

  <div class="card">
    <div class="row"><h2 class="grow">Services</h2>{#if loading}<span class="muted small">Refreshing…</span>{/if}</div>
    <div class="table">
      <table>
        <thead><tr><th>Service</th><th class="num">CPU</th><th class="num">Memory</th><th class="num">Files</th><th class="num">Database</th></tr></thead>
        <tbody>
          {#each usage.services as s (s.name)}
            <tr class={{ off: !s.running }}>
              <td>{s.title}{#if !s.running} <span class="pill bad">stopped</span>{/if}</td>
              <td class="num">{s.running ? pct(s.cpuPercent) : ''}</td>
              <td class="num">{s.running ? bytes(s.memBytes) : ''}</td>
              <td class="num">{s.fileBytes ? bytes(s.fileBytes) : ''}</td>
              <td class="num">{s.dbBytes ? bytes(s.dbBytes) : ''}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
    <p class="muted small">Databases live inside PostgreSQL's files, so they're counted there too. Storage per person is on the Users page.</p>
  </div>
{/if}

<style>
  .small { font-size: 13px; }
  .tiles { display: grid; grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); gap: 16px; }
  .tile { display: flex; flex-direction: column; gap: 4px; }
  .tile strong { font-size: 1.6rem; }
  .table { overflow-x: auto; }
  table { width: 100%; border-collapse: collapse; }
  th { text-align: left; font-size: 13px; color: var(--muted); font-weight: 600; padding: 6px 8px; border-bottom: 1px solid var(--line); }
  td { padding: 9px 8px; border-bottom: 1px solid var(--line); }
  .num { text-align: right; font-variant-numeric: tabular-nums; }
  tr.off td { opacity: 0.55; }
</style>
