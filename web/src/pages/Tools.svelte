<script lang="ts">
  import { onMount } from 'svelte';
  import { followJob, get, post, type Job, type ToolTest, type ToolsInfo } from '../lib/api';
  import JobLog from '../lib/JobLog.svelte';

  type Tool = keyof ToolsInfo;

  let info = $state<ToolsInfo | null>(null);
  let job = $state<Job | null>(null);
  let error = $state('');
  let testing = $state<Tool | null>(null);
  let tests = $state<Partial<Record<Tool, ToolTest>>>({});

  async function load() {
    try {
      info = await get<ToolsInfo>('/api/tools');
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function turn(tool: Tool, on: boolean) {
    error = '';
    delete tests[tool];
    try {
      const res = await post<{ job: Job }>(`/api/tools/${tool}/${on ? 'enable' : 'disable'}`);
      await followJob(res.job.id, (j) => (job = j));
      await load();
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function test(tool: Tool) {
    testing = tool;
    delete tests[tool];
    try {
      tests[tool] = await post<ToolTest>(`/api/tools/${tool}/test`);
    } catch (e) {
      tests[tool] = { ok: false, detail: (e as Error).message };
    } finally {
      testing = null;
    }
  }

  onMount(load);
</script>

<h1>AI tools</h1>
<p class="muted">
  Tools this server lends to the AI models people chat with in Swarm. Anyone with an account here can use the ones you
  turn on, from their phone too. Swarm uses them once it's signed in to this server.
</p>

{#if error}<div class="notice bad">{error}</div>{/if}

{#snippet controls(tool: Tool, on: boolean, label: string)}
  <div class="row">
    {#if on}
      <button class="primary" onclick={() => test(tool)} disabled={testing !== null}>{testing === tool ? 'Testing…' : 'Test'}</button>
      <button onclick={() => turn(tool, false)} disabled={job?.state === 'running'}>Turn {label} off</button>
    {:else}
      <button class="primary" onclick={() => turn(tool, true)} disabled={job?.state === 'running'}>Turn {label} on</button>
    {/if}
  </div>
  {#if tests[tool]}
    <div class={['notice', tests[tool]?.ok ? 'good' : 'bad']}>{tests[tool]?.detail}</div>
  {/if}
{/snippet}

{#if info}
  <div class="card">
    <div class="row">
      <h2 class="grow">Code sandbox</h2>
      <span class={['pill', info.sandbox ? 'good' : 'warn']}>{info.sandbox ? 'On' : 'Off'}</span>
    </div>
    <p>
      Lets a model run Python, JavaScript and shell commands to work on data, draw charts and check its own code. Each run
      gets a container of its own, which is removed when it ends.
    </p>
    <ul>
      <li>It has no network, so it can't reach the internet, your home network or your other services.</li>
      <li>It sees only the files sent with that run, never Honeycomb's or anyone else's.</li>
      <li>It can use 1 GB of memory and two processor cores, for five minutes at most.</li>
      <li>Code and files are sent here to run and deleted afterwards. The activity log notes who ran code, not what it was.</li>
    </ul>
    <p class="muted small">
      Containers share this server's Linux kernel, so a hole in the kernel could let code out. If you give accounts to
      people you don't know, install <a href="https://gvisor.dev/docs/user_guide/install/" target="_blank" rel="noreferrer">gVisor</a>
      for Docker first. Honeycomb uses it when it's there, and Test says which one you have.
    </p>
    {@render controls('sandbox', info.sandbox, 'the sandbox')}
    {#if !info.sandbox}<p class="muted small">This downloads a few hundred MB the first time.</p>{/if}
  </div>

  <div class="card">
    <div class="row">
      <h2 class="grow">Web search</h2>
      <span class={['pill', info.search ? 'good' : 'warn']}>{info.search ? 'On' : 'Off'}</span>
    </div>
    <p>
      Lets a model look things up. Honeycomb runs <a href="https://docs.searxng.org/" target="_blank" rel="noreferrer">SearXNG</a>,
      which asks several search engines and needs no account or key.
    </p>
    <p class="muted small">
      The search engines see your server's address and what was searched for, but not who asked. They sometimes turn a server
      away for a while when it asks a lot, and then fewer results come back.
    </p>
    {@render controls('search', info.search, 'search')}
  </div>

  {#if job}<JobLog {job} />{/if}
{/if}

<style>
  .small { font-size: 13px; }
  .row + .notice { margin-top: 14px; }
</style>
