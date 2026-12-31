<script lang="ts">
  import { onMount } from 'svelte';
  import { followJob, get, post, put, type Job, type PushInfo, type PushTest } from '../lib/api';
  import JobLog from '../lib/JobLog.svelte';

  let info = $state<PushInfo | null>(null);
  let appId = $state('');
  let hostPort = $state(5005);
  let job = $state<Job | null>(null);
  let error = $state('');
  let test = $state<PushTest | null>(null);
  let testing = $state(false);
  let fileInput = $state<HTMLInputElement | null>(null);

  async function load() {
    try {
      info = await get<PushInfo>('/api/push');
      appId = info.appId;
      hostPort = info.hostPort;
      error = '';
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function runJob(p: Promise<{ job: Job }>) {
    error = '';
    test = null;
    try {
      const res = await p;
      await followJob(res.job.id, (j) => (job = j));
      await load();
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function upload(e: Event) {
    const file = (e.currentTarget as HTMLInputElement).files?.[0];
    if (!file) return;
    if (file.size > 64 * 1024) {
      error = "That file is too big to be a service account key.";
      return;
    }
    const key = await file.text();
    if (fileInput) fileInput.value = '';
    await runJob(post('/api/push/key', { key }));
  }

  async function runTest() {
    testing = true;
    test = null;
    try {
      test = await post<PushTest>('/api/push/test');
    } catch (e) {
      test = { ok: false, detail: (e as Error).message };
    } finally {
      testing = false;
    }
  }

  onMount(load);
</script>

<h1>Push</h1>
<p class="muted">
  Sygnal is the push gateway: when a message arrives, Synapse tells Sygnal, and Sygnal wakes Nectar through Google's
  Firebase Cloud Messaging, so notifications arrive even when the app is closed. Nectar sends its pushes to
  <code>/_matrix/push/v1/notify</code> on your Matrix address.
</p>

{#if error}<div class="notice bad">{error}</div>{/if}

{#if info}
  <div class="card">
    <div class="row">
      <h2 class="grow">Status</h2>
      {#if info.enabled}
        <span class={['pill', info.health === 'healthy' ? 'good' : info.health ? 'bad' : 'warn']}>{info.state}{info.health ? ` · ${info.health}` : ''}</span>
      {:else}
        <span class="pill warn">Off</span>
      {/if}
    </div>
    {#if info.enabled}
      <div class="row">
        <button class="primary" onclick={runTest} disabled={testing}>{testing ? 'Sending…' : 'Send a test push'}</button>
        <button onclick={() => runJob(post('/api/push/disable'))} disabled={job?.state === 'running'}>Turn push off</button>
      </div>
      {#if test}
        <div class={['notice', test.ok ? 'good' : 'bad']}>
          <p>{test.detail}</p>
          {#if test.fix}<p class="muted">{test.fix}</p>{/if}
          {#if test.log}<pre>{test.log}</pre>{/if}
        </div>
      {/if}
      <p class="muted small">
        The test sends a push for a made-up device. Google has to accept the key and Firebase has to answer, so it proves
        everything up to the phone without disturbing one.
      </p>
    {:else}
      <button class="primary" onclick={() => runJob(post('/api/push/enable'))} disabled={!info.hasKey || job?.state === 'running'}>Turn push on</button>
      {#if !info.hasKey}<span class="muted small">Upload the Firebase key first.</span>{/if}
    {/if}
  </div>

  <div class="card">
    <h2>Firebase key</h2>
    {#if info.hasKey}
      <p>Key for <strong>{info.projectId}</strong> <span class="muted">({info.clientEmail})</span> is stored on this server.</p>
    {:else}
      <p class="muted">No key yet.</p>
    {/if}
    <p class="muted small">
      In the <a href="https://console.firebase.google.com/" target="_blank" rel="noreferrer">Firebase console</a>, open
      the project Nectar was built with, then Project settings, Service accounts, Generate new private key. Upload that
      JSON file here. It's saved next to Sygnal's config, only readable on this server, and never shown again or sent
      anywhere else.
    </p>
    <label class="upload">
      <span>{info.hasKey ? 'Replace the key' : 'Upload the key'}</span>
      <input bind:this={fileInput} type="file" accept="application/json,.json" onchange={upload} disabled={job?.state === 'running'} />
    </label>
  </div>

  <div class="card">
    <h2>Options</h2>
    <label>
      <span>App ID</span>
      <input type="text" bind:value={appId} spellcheck="false" />
      <small>The app ID Nectar registers its pusher with. Only change it for your own build of Nectar.</small>
    </label>
    <label>
      <span>Host port</span>
      <input type="number" min="0" max="65535" bind:value={hostPort} />
      <small>Only opened when the proxy goes through the server's address (see <a href="#settings">Settings</a>). 0 never opens it.</small>
    </label>
    <button onclick={() => runJob(put('/api/push', { appId, hostPort: Number(hostPort) }))} disabled={job?.state === 'running'}>
      {info.enabled ? 'Save and restart Sygnal' : 'Save'}
    </button>
  </div>

  {#if job}<JobLog {job} />{/if}
{/if}

<style>
  .small { font-size: 13px; }
  .upload input { padding: 8px 0; }
  .row + .notice { margin-top: 14px; }
</style>
