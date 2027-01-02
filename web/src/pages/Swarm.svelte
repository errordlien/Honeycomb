<script lang="ts">
  import { onMount } from 'svelte';
  import { followJob, get, put, type Job, type SwarmInfo } from '../lib/api';
  import JobLog from '../lib/JobLog.svelte';

  let info = $state<SwarmInfo | null>(null);
  let bot = $state('');
  let homeNetwork = $state(false);
  let job = $state<Job | null>(null);
  let error = $state('');
  let busy = $derived(job?.state === 'running');

  async function load() {
    try {
      info = await get<SwarmInfo>('/api/swarm');
      bot = info.bot;
      homeNetwork = info.homeNetwork;
      error = '';
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function save(enabled: boolean) {
    if (!enabled && info?.enabled && !confirm("Turn Swarm off? Nobody's assistant answers or runs tasks until you turn it on again. What they've set up is kept.")) return;
    error = '';
    try {
      const res = await put<{ job: Job }>('/api/swarm', { enabled, homeNetwork, bot });
      await followJob(res.job.id, (j) => (job = j));
      await load();
    } catch (e) {
      error = (e as Error).message;
    }
  }

  onMount(load);
</script>

<h1>Swarm</h1>
<p class="muted">
  Gives everyone on this server their own always-on assistant. It does all the work
  of the <a href="https://github.com/errordlien/swarm" target="_blank" rel="noreferrer">Swarm</a> app once they sign in there, answers
  in a chat in Nectar, and can do things at set times and message them about it. Each person connects their own models and tools.
</p>

{#if error}<div class="notice bad">{error}</div>{/if}

{#if info}
  <div class="card">
    <div class="row">
      <h2 class="grow">Status</h2>
      {#if info.enabled}
        <span class={['pill', info.health === 'healthy' ? 'good' : info.health === 'unhealthy' ? 'bad' : 'warn']}>{info.state}{info.health ? ` · ${info.health}` : ''}</span>
      {:else}
        <span class="pill warn">Off</span>
      {/if}
    </div>
    {#if info.enabled}
      <p>People write to <code>{info.botId}</code>, or open their page from <a href="#me">My account</a>.</p>
    {/if}
    {#if info.enabled}
      <p class="muted">
        {#if info.chip}
          <strong>After a power cut or reboot:</strong> this server's security chip (TPM) opens people's assistants again. Nobody has to do anything.
        {:else if info.chipProblem}
          <strong>After a power cut or reboot:</strong> this server's security chip (TPM) can't be used ({info.chipProblem}). Each
          assistant waits until one of that person's Swarm apps comes by and opens it, which happens by itself. Updates and restarts of Swarm aren't affected.
        {:else}
          <strong>After a power cut or reboot:</strong> once the first person has signed in with the Swarm app, this shows whether this server's security chip (TPM) can be used.
        {/if}
      </p>
    {/if}
    {#if !info.used}
      <label>
        <span>The assistant's name</span>
        <input type="text" bind:value={bot} spellcheck="false" autocapitalize="off" />
        <small>Its Matrix account, before the colon. It can't change after you've turned Swarm on.</small>
      </label>
    {/if}
    <label class="check">
      <input type="checkbox" bind:checked={homeNetwork} />
      <span>
        Let assistants reach your home network
        <small>
          Needed for models or tools that run on another computer at home, such as Ollama. Everyone on this server could
          then have their assistant connect to devices in your home, and to pages this server shows your home network.
        </small>
      </span>
    </label>
    <div class="row">
      {#if info.enabled}
        <button class="primary" onclick={() => save(true)} disabled={busy || homeNetwork === info.homeNetwork}>Save and restart Swarm</button>
        <button onclick={() => save(false)} disabled={busy}>Turn Swarm off</button>
      {:else}
        <button class="primary" onclick={() => save(true)} disabled={busy || !bot}>Turn Swarm on</button>
        <span class="muted small">Synapse restarts, which takes about a minute.</span>
      {/if}
    </div>
  </div>

  <div class="card">
    <h2>Good to know</h2>
    <ul>
      <li>
        <strong>What this server can read.</strong> Chats with the assistant are end-to-end encrypted, so Synapse can't read
        them. What it saves is encrypted with a key that only the person's Matrix account opens, so a copy of this server's drive
        or a backup shows nothing. The assistant runs here, so someone with full control of this server could still get at one
        that's running.
      </li>
      <li><strong>Where it goes.</strong> What people write goes to the model they picked. They pay for that themselves, with their own key.</li>
      <li><strong>Other chats.</strong> The assistant sees the chat it has with each person, and no others unless that person connects it to them.</li>
      <li><strong>Asking first.</strong> It shows each person what it wants to do with a tool and waits for a yes, unless they've allowed that tool for good.</li>
      <li><strong>Limits.</strong> Each person's tasks stop for the day at 500,000 tokens. They can change that on their page.</li>
      <li>
        <strong>Its page.</strong> That's at <code>/_honeycomb/swarm/</code> on your Matrix address and uses the
        <code>/_honeycomb/</code> line from <a href="#proxy">Proxy &amp; checks</a>. The checks there show whether it opens.
      </li>
    </ul>
  </div>

  {#if job}<JobLog {job} />{/if}
{/if}

<style>
  .small { font-size: 13px; }
  li { margin-bottom: 6px; }
  ul { margin: 0; padding-left: 22px; }
</style>
