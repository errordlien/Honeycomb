<script lang="ts">
  import type { Job } from './api';
  let { job }: { job: Job } = $props();
</script>

<div class="job">
  <div class="row">
    <strong>{job.title}</strong>
    {#if job.state === 'running'}
      <span class="pill warn">Working…</span>
    {:else if job.state === 'succeeded'}
      <span class="pill good">Done</span>
    {:else}
      <span class="pill bad">Failed</span>
    {/if}
  </div>
  <pre>{(job.lines ?? []).join('\n') || 'Starting…'}</pre>
  {#if job.error}
    <pre class="error">{job.error}</pre>
  {/if}
</div>

<style>
  .job { display: grid; gap: 10px; margin-top: 12px; }
  pre { max-height: 360px; }
</style>
