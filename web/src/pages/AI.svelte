<script lang="ts">
  import { onMount } from 'svelte';
  import { followJob, get, post, put, type AIInfo, type Job } from '../lib/api';
  import JobLog from '../lib/JobLog.svelte';

  let info = $state<AIInfo | null>(null);
  let publicUrl = $state('');
  let job = $state<Job | null>(null);
  let error = $state('');
  let host = $derived.by(() => {
    try {
      return new URL(publicUrl).host;
    } catch {
      return '';
    }
  });

  async function load() {
    try {
      info = await get<AIInfo>('/api/ai');
      publicUrl = info.publicUrl || info.suggestedUrl;
      error = '';
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function save(enabled: boolean) {
    if (!enabled && info?.enabled && info.keys && !confirm('Turn AI access off? Every assistant stops working until you turn it on again. Keys are kept until you delete them.')) return;
    error = '';
    try {
      const res = await put<{ job: Job }>('/api/ai', { enabled, publicUrl: enabled ? publicUrl : info?.publicUrl });
      await followJob(res.job.id, (j) => (job = j));
      await load();
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function forget() {
    if (!confirm("Delete everyone's API keys, and what opens their encrypted chats? This can't be undone. People can make new ones if you turn AI access on again.")) return;
    error = '';
    try {
      const res = await post<{ job: Job }>('/api/ai/forget');
      await followJob(res.job.id, (j) => (job = j));
      await load();
    } catch (e) {
      error = (e as Error).message;
    }
  }

  onMount(load);
</script>

<h1>AI access</h1>
<p class="muted">
  Lets people connect ChatGPT, Claude, Lumo or another assistant to their own chats, to find and read messages and to
  answer them. Each person makes their own API keys on <a href="#me">My account</a>, and a key only ever reaches the
  chats of the person who made it. Assistants connect with
  <a href="https://modelcontextprotocol.io/" target="_blank" rel="noreferrer">MCP</a>.
</p>

{#if error}<div class="notice bad">{error}</div>{/if}

{#if info}
  <div class="card">
    <div class="row">
      <h2 class="grow">Status</h2>
      <span class={['pill', info.enabled ? 'good' : 'warn']}>{info.enabled ? 'On' : 'Off'}</span>
    </div>
    {#if info.enabled}
      <p>
        Assistants connect to <code>{info.mcpUrl}</code>.
        {info.people} {info.people === 1 ? 'person has' : 'people have'} {info.keys} {info.keys === 1 ? 'key' : 'keys'}.
      </p>
    {/if}
    <label>
      <span>AI address</span>
      <input type="url" bind:value={publicUrl} placeholder="https://matrix.example.com/ai/" spellcheck="false" />
      <small>
        A path on your Matrix address, or a subdomain of its own. ChatGPT and Claude connect from their own servers, so it
        has to be reachable from the internet. Only AI access answers there; these admin pages stay where they are.
      </small>
    </label>
    <div class="row">
      {#if info.enabled}
        <button class="primary" onclick={() => save(true)} disabled={!publicUrl || job?.state === 'running'}>Save</button>
        <button onclick={() => save(false)} disabled={job?.state === 'running'}>Turn AI access off</button>
      {:else}
        <button class="primary" onclick={() => save(true)} disabled={!publicUrl || job?.state === 'running'}>Turn AI access on</button>
        {#if info.keys}
          <button class="danger" onclick={forget} disabled={job?.state === 'running'}>Delete all {info.keys} {info.keys === 1 ? 'key' : 'keys'}</button>
        {/if}
      {/if}
    </div>
  </div>

  <div class="card">
    <h2>To finish the setup</h2>
    <ol>
      {#if host !== info.sharedHost}
        <li>Add a DNS record for <code>{host || 'ai.example.com'}</code>, like the one for your Matrix address.</li>
        <li>Copy the AI access block from <a href="#proxy">Proxy &amp; checks</a> into your proxy, then run the checks there.</li>
      {:else}
        <li>
          Copy the AI access lines from the <code>{host}</code> part of <a href="#proxy">Proxy &amp; checks</a> into the same part
          of your proxy, then run the checks there. No new DNS record is needed.
        </li>
      {/if}
      <li>Make a key on <a href="#me">My account</a> and connect your assistant.</li>
    </ol>
  </div>

  <div class="card">
    <h2>Before you turn it on</h2>
    <ul>
      <li>Whatever an assistant reads goes to the company that runs it, including what other people wrote in the chat.</li>
      <li>
        Encrypted chats, which includes bridged ones, stay closed until a person opens them from another device or with
        their recovery key. What opens them is locked with that person's API keys, which this server doesn't keep, so it
        can only read them while an assistant is connected and for 15 minutes after.
      </li>
      <li>API keys aren't in backups. After a restore, people make new ones.</li>
    </ul>
  </div>

  {#if job}<JobLog {job} />{/if}
{/if}

<style>
  li { margin-bottom: 6px; }
  ol, ul { margin: 0; padding-left: 22px; }
</style>
