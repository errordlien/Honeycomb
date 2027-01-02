<script lang="ts">
  import { onDestroy, onMount } from 'svelte';
  import { followJob, get, post, type Job, type ToolTest, type ToolsInfo } from '../lib/api';
  import JobLog from '../lib/JobLog.svelte';

  type Tool = 'sandbox' | 'internet' | 'windows' | 'browser' | 'search';

  let info = $state<ToolsInfo | null>(null);
  let job = $state<Job | null>(null);
  let error = $state('');
  let testing = $state<Tool | null>(null);
  let tests = $state<Partial<Record<Tool, ToolTest>>>({});
  let own = $state(false);
  let address = $state('');

  async function load() {
    try {
      info = await get<ToolsInfo>('/api/tools');
      own = info.searchUrl !== '';
      address = info.searchUrl || address;
    } catch (e) {
      error = (e as Error).message;
    }
  }

  const win = $derived<ToolsInfo['windowsState']>(info?.windowsState ?? { ready: false, building: false });

  // What's picked isn't what's in use yet.
  const changed = $derived(info !== null && (own ? address.trim() !== info.searchUrl : info.searchUrl !== ''));

  async function turn(tool: Tool, on: boolean) {
    error = '';
    delete tests[tool];
    try {
      const res = await post<{ job: Job }>(`/api/tools/${tool}/${on ? 'enable' : 'disable'}`, tool === 'search' && on && own ? { url: address } : {});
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

  // Windows installs by itself, so this looks how far it is.
  const look = setInterval(() => info?.windowsState.building && load(), 5000);
  onDestroy(() => clearInterval(look));

  const day = (at: string) => new Date(at).toLocaleDateString(undefined, { day: 'numeric', month: 'long', year: 'numeric' });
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
      Lets a model run Python, JavaScript, PowerShell, Terraform and shell commands to work on data, draw charts and check its
      own code, and to change Word, Excel, PowerPoint and PDF files with LibreOffice and Anthropic's own tools. Each run gets a container of
      its own, which is removed when it ends.
    </p>
    <ul>
      <li>It has no network, so it can't reach the internet, your home network or your other services. You can let it reach some of the internet below.</li>
      <li>It sees only the files sent from that chat, never Honeycomb's or anyone else's.</li>
      <li>It can use 2 GB of memory and two processor cores, for five minutes at most.</li>
      <li>Code and files are sent here to run. A chat's folder is deleted two hours after its last use, the rest at once. The activity log notes who ran code, not what it was.</li>
    </ul>
    <p class="muted small">
      Containers share this server's Linux kernel, so a hole in the kernel could let code out. If you give accounts to
      people you don't know, install <a href="https://gvisor.dev/docs/user_guide/install/" target="_blank" rel="noreferrer">gVisor</a>
      for Docker first. Honeycomb uses it when it's there, and Test says which one you have.
    </p>
    {@render controls('sandbox', info.sandbox, 'the sandbox')}
    {#if !info.sandbox}<p class="muted small">This downloads about 1 GB the first time.</p>{/if}
  </div>

  <div class="card">
    <div class="row">
      <h2 class="grow">Internet for the sandbox</h2>
      <span class={['pill', info.internet && info.sandbox ? 'good' : 'warn']}>{info.internet && info.sandbox ? 'On' : 'Off'}</span>
    </div>
    <p>
      Lets code download what it needs, such as PowerShell modules, Terraform providers and Python packages, and check
      commands against the real thing.
    </p>
    <ul>
      <li>Swarm asks the person first, and names the sites. A run can reach those and no others.</li>
      <li>It can't reach your home network, this server or your other services.</li>
      <li>Code that has internet can also send out what it was given: the files and text that went with that run. So only sites a person trusts should be allowed.</li>
      <li>A run with internet can use 4 GB of memory, for fifteen minutes at most. Two can run at once.</li>
      <li>The sites see this server's address. The activity log notes who ran code and which sites it was allowed.</li>
    </ul>
    {#if info.sandbox}{@render controls('internet', info.internet, 'internet')}
    {:else}<p class="muted small">Turn the code sandbox on first.</p>{/if}
  </div>

  <div class="card">
    <div class="row">
      <h2 class="grow">Windows sandbox</h2>
      <span class={['pill', info.windows && win.ready ? 'good' : 'warn']}>
        {!info.windows ? 'Off' : win.building ? 'Installing' : win.ready ? 'On' : win.ended ? 'Evaluation ended' : 'Not installed'}
      </span>
    </div>
    <p>
      For PowerShell that only works on Windows, such as the ActiveDirectory, GroupPolicy, DNS, DHCP and Hyper-V modules.
      It's a Windows Server 2025 in a virtual machine. Swarm uses it only when a job needs it, and Linux for the rest.
    </p>
    <ul>
      <li>Each run gets a fresh copy, which is deleted afterwards. It has the same limits as the Linux sandbox: only that chat's files, and no internet unless the person allows it some sites.</li>
      <li>It needs virtualisation turned on in the server's BIOS, 45 GB of free disk while it installs and about 15 GB after that.</li>
      <li>It uses 4 to 8 GB of memory while it runs, depending on what's free. One run at a time. After a run, the next copy waits ready for 15 minutes and then stops.</li>
      <li>It comes with a test domain, hive.test, with made-up people, groups and computers. Code can look them up and change them, and every run starts with the same ones. It has nothing to do with any domain of yours.</li>
    </ul>
    <p class="muted small">
      This is <a href="https://www.microsoft.com/evalcenter/evaluate-windows-server-2025" target="_blank" rel="noreferrer">Microsoft's free evaluation</a>,
      downloaded from Microsoft. Installing it means you accept Microsoft's terms for it. It's for trying things out and ends after 180
      days. Honeycomb stops using it then, until you install it again.
    </p>
    {#if info.windows && win.ready}
      <p>{win.name}{win.until ? `, until ${day(win.until)}` : ''}{win.domain ? `, with the test domain ${win.domain}` : ''}.</p>
      {#if !win.domain}<p class="muted small">This one was installed before there was a test domain. Install it again to get one.</p>{/if}
    {/if}
    {#if win.detail}
      <div class={['notice', win.building ? '' : 'bad']}>{win.detail}{win.building ? '. You can leave this page.' : ''}</div>
    {/if}
    {#if !info.sandbox}<p class="muted small">Turn the code sandbox on first.</p>
    {:else if !info.windows}
      <div class="row"><button class="primary" onclick={() => turn('windows', true)} disabled={job?.state === 'running'}>Install Windows</button></div>
      <p class="muted small">It downloads about 9 GB, and then takes around three quarters of an hour.</p>
    {:else}
      <div class="row">
        {#if win.ready}<button class="primary" onclick={() => test('windows')} disabled={testing !== null}>{testing === 'windows' ? 'Testing…' : 'Test'}</button>{/if}
        {#if !win.building}<button onclick={() => turn('windows', true)} disabled={job?.state === 'running'}>{win.ready || win.ended ? 'Install it again' : 'Try again'}</button>{/if}
        <button onclick={() => turn('windows', false)} disabled={job?.state === 'running'}>{win.building ? 'Stop and delete' : 'Turn off and delete Windows'}</button>
      </div>
      {#if tests.windows}<div class={['notice', tests.windows.ok ? 'good' : 'bad']}>{tests.windows.detail}</div>{/if}
    {/if}
  </div>

  <div class="card">
    <div class="row">
      <h2 class="grow">Browser</h2>
      <span class={['pill', info.browser ? 'good' : 'warn']}>{info.browser ? 'On' : 'Off'}</span>
    </div>
    <p>
      Lets a model use websites for a person: open pages, click, and fill in forms. Each person can choose this or a browser
      on their own PC, and can watch it in Swarm or step in to sign in somewhere.
    </p>
    <ul>
      <li>Everyone gets a browser of their own, in a container and on a network that nobody else's is on. It starts when it's needed and stops ten minutes after its last use.</li>
      <li>Searches don't use that one. Each question gets a new, empty browser in a container of its own, which is deleted afterwards, so websites find no cookies or sign-ins there.</li>
      <li>It can open sites on the public internet. It can't reach your home network, this server or your other services.</li>
      <li>Cookies and sign-ins are encrypted on the disk with a key that only each person's Swarm on this server has, and aren't in backups. For people who don't use that, they go when Honeycomb restarts. Each person can delete their own from Swarm.</li>
      <li>Someone in control of this server while it runs could still get at them. People who'd rather not have that should use the browser on their PC.</li>
      <li>One can use 2 GB of memory. Four people can have one open at once. Sites see this server's address, and some turn servers away or ask for a captcha.</li>
    </ul>
    {@render controls('browser', info.browser, 'the browser')}
    {#if !info.browser}<p class="muted small">This downloads about 300 MB the first time.</p>{/if}
  </div>

  <div class="card">
    <div class="row">
      <h2 class="grow">Web search</h2>
      <span class={['pill', info.search ? 'good' : 'warn']}>{info.search ? 'On' : 'Off'}</span>
    </div>
    <p>
      Lets a model look things up with <a href="https://docs.searxng.org/" target="_blank" rel="noreferrer">SearXNG</a>,
      which asks several search engines and needs no account or key.
    </p>
    <label class="check"><input type="radio" name="searxng" value={false} bind:group={own} /> <span class="plain">Run one here</span></label>
    <label class="check"><input type="radio" name="searxng" value={true} bind:group={own} /> <span class="plain">Use a SearXNG I already have</span></label>
    {#if own}
      <label>
        <span>Its address</span>
        <input type="text" bind:value={address} placeholder="http://192.168.1.10:8080" autocomplete="off" spellcheck="false" />
      </label>
      <p class="muted small">
        Use the server's address on your network and SearXNG's port. SearXNG only answers programs once <code>json</code> is
        in its settings.yml, under <code>search</code>, <code>formats</code>. Honeycomb checks that before it switches, and
        then doesn't run one of its own.
      </p>
    {/if}
    {#if info.search && changed}
      <div class="row"><button class="primary" onclick={() => turn('search', true)} disabled={job?.state === 'running' || (own && !address.trim())}>{own ? 'Use this SearXNG' : 'Run one here instead'}</button></div>
    {/if}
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
  .plain { font-weight: inherit; margin: 0; }
  label.check { margin-bottom: 8px; }
</style>
