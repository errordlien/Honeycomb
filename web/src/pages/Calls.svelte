<script lang="ts">
  import { onMount } from 'svelte';
  import { followJob, get, post, put, type CallsInfo, type CallsTest, type Job } from '../lib/api';
  import JobLog from '../lib/JobLog.svelte';

  let info = $state<CallsInfo | null>(null);
  let publicUrl = $state('');
  let hostPort = $state(7880);
  let authHostPort = $state(8092);
  let tcpPort = $state(7881);
  let udpPort = $state(7882);
  let nodeIp = $state('');
  let localProxyIp = $state('');
  let remotePublish = $state(false);
  let mediaProxy = $state(false);
  let job = $state<Job | null>(null);
  let error = $state('');
  let tests = $state<CallsTest[] | null>(null);
  let testing = $state(false);

  let host = $derived.by(() => {
    try {
      return new URL(publicUrl).host;
    } catch {
      return '';
    }
  });

  async function load() {
    try {
      info = await get<CallsInfo>('/api/calls');
      publicUrl = info.publicUrl;
      hostPort = info.hostPort;
      authHostPort = info.authHostPort;
      tcpPort = info.tcpPort;
      udpPort = info.udpPort;
      nodeIp = info.nodeIp;
      localProxyIp = info.localProxyIp;
      remotePublish = info.remotePublish;
      mediaProxy = info.mediaProxy;
      if (!publicUrl) {
        const st = await get<{ serverName: string }>('/api/settings');
        if (st.serverName) publicUrl = `https://rtc.${st.serverName.split(':')[0]}/`;
      }
      error = '';
    } catch (e) {
      error = (e as Error).message;
    }
  }

  function body() {
    return {
      publicUrl,
      hostPort: Number(hostPort),
      authHostPort: Number(authHostPort),
      tcpPort: Number(tcpPort),
      udpPort: Number(udpPort),
      nodeIp: nodeIp.trim(),
      localProxyIp: localProxyIp.trim(),
      remotePublish,
      mediaProxy,
    };
  }

  async function runJob(p: Promise<{ job: Job }>) {
    error = '';
    tests = null;
    try {
      const res = await p;
      await followJob(res.job.id, (j) => (job = j));
      await load();
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function turnOn() {
    // Save the form first so the address and ports are the ones on screen.
    await runJob(put('/api/calls', body()));
    if (job?.state === 'succeeded') await runJob(post('/api/calls/enable'));
  }

  async function runTest() {
    testing = true;
    tests = null;
    try {
      tests = await post<CallsTest[]>('/api/calls/test');
    } catch (e) {
      tests = [{ name: 'Test', ok: false, detail: (e as Error).message }];
    } finally {
      testing = false;
    }
  }

  function pill(state: string, health: string) {
    return health === 'healthy' ? 'good' : health || state !== 'running' ? 'bad' : 'warn';
  }

  onMount(load);
</script>

<h1>Calls</h1>
<p class="muted">
  Voice and video calls and screen sharing in Matrix rooms, for Nectar, Element and Element Call. Honeycomb runs a
  <a href="https://livekit.io/" target="_blank" rel="noreferrer">LiveKit</a> media server and
  <a href="https://github.com/element-hq/lk-jwt-service" target="_blank" rel="noreferrer">lk-jwt-service</a>, which
  gives people in a room a ticket to its call. Synapse tells apps where to find them. Calls only work in Matrix rooms:
  bridged WhatsApp, Signal or Messenger chats can't carry them.
</p>

{#if error}<div class="notice bad">{error}</div>{/if}

{#if info}
  <div class="card">
    <div class="row">
      <h2 class="grow">Status</h2>
      {#if info.enabled}
        <span class={['pill', pill(info.livekit, info.livekitHealth)]}>LiveKit: {info.livekit}{info.livekitHealth ? ` · ${info.livekitHealth}` : ''}</span>
        <span class={['pill', pill(info.auth, info.authHealth)]}>Tokens: {info.auth}{info.authHealth ? ` · ${info.authHealth}` : ''}</span>
      {:else}
        <span class="pill warn">Off</span>
      {/if}
    </div>
    {#if info.enabled}
      <p>Apps connect to <code>{info.livekitUrl}</code> and get tickets from <code>{info.authServiceUrl}</code> or through Synapse.</p>
      <div class="row">
        <button class="primary" onclick={runTest} disabled={testing}>{testing ? 'Testing…' : 'Test calls'}</button>
        <button onclick={() => runJob(post('/api/calls/disable'))} disabled={job?.state === 'running'}>Turn calls off</button>
      </div>
      {#if tests}
        <ul class="tests">
          {#each tests as t (t.name)}
            <li class={t.ok ? 'ok' : 'bad'}>
              <strong>{t.ok ? '✓' : '✗'} {t.name}</strong>
              <span class="muted">{t.detail}</span>
              {#if t.fix}<span>{t.fix}</span>{/if}
            </li>
          {/each}
        </ul>
        <p class="muted small">This tests the inside. Proxy &amp; checks tests the addresses from outside.</p>
      {/if}
    {:else}
      <button class="primary" onclick={turnOn} disabled={!publicUrl || job?.state === 'running'}>Turn calls on</button>
      <span class="muted small">Synapse restarts once to pick up the call settings.</span>
    {/if}
  </div>

  <div class="card">
    <h2>Your router</h2>
    <p>
      {#if info.mediaProxy}
        Audio and video go through Caddy. Its container has to publish these two ports, and your router has to forward
        them to Caddy, with the same numbers all the way:
      {:else}
        Audio and video go straight to this server, not through your reverse proxy. Forward these two ports on your
        router to this machine, with the same numbers on both sides:
      {/if}
    </p>
    <ul>
      <li><strong>{tcpPort}/TCP</strong> for media over TCP (used when UDP is blocked)</li>
      <li><strong>{udpPort}/UDP</strong> for media (all calls share this one port)</li>
    </ul>
    <p class="muted small">
      Also add a DNS record for <code>{host || 'rtc.example.com'}</code> and the calls block from the Proxy page.
      lk-jwt-service talks to LiveKit through that public address too, so this server must be able to reach its own
      domain. Most routers allow that; if yours doesn't ("NAT loopback"), set your proxy's LAN address below.
    </p>
  </div>

  <div class="card">
    <h2>Options</h2>
    <label>
      <span>Calls address</span>
      <input type="url" bind:value={publicUrl} placeholder="https://rtc.example.com/" spellcheck="false" />
      <small>Its own subdomain. Apps open <code>wss://{host || 'rtc.example.com'}</code> for calls and <code>/livekit/jwt</code> on it for tickets.</small>
    </label>
    <div class="grid">
      <label>
        <span>Media port (TCP)</span>
        <input type="number" min="1024" max="65535" bind:value={tcpPort} />
      </label>
      <label>
        <span>Media port (UDP)</span>
        <input type="number" min="1024" max="65535" bind:value={udpPort} />
      </label>
      <label>
        <span>LiveKit host port</span>
        <input type="number" min="0" max="65535" bind:value={hostPort} />
        <small>Only opened when the proxy goes through the server's address (see <a href="#settings">Settings</a>). 0 never opens it.</small>
      </label>
      <label>
        <span>Token service host port</span>
        <input type="number" min="0" max="65535" bind:value={authHostPort} />
        <small>For lk-jwt-service, opened in the same cases.</small>
      </label>
    </div>
    <label>
      <span>Public IP (optional)</span>
      <input type="text" bind:value={nodeIp} placeholder="Found automatically" spellcheck="false" />
      <small>LiveKit finds your public IP itself. Set it only if that guess is wrong, for example behind a VPN.</small>
    </label>
    <label>
      <span>Your proxy's LAN address (optional)</span>
      <input type="text" bind:value={localProxyIp} placeholder="Use public DNS" spellcheck="false" />
      <small>For example 192.168.1.10. The token service then reaches <code>{host || 'rtc.example.com'}</code> through your proxy on the LAN instead of your public IP.</small>
    </label>
    <label class="check">
      <input type="checkbox" bind:checked={remotePublish} />
      <span>
        Let people on other servers send video through this one
        <small>
          Off: people from other Matrix servers can join calls here, but they send their own audio and video through their
          server's call service. On: anyone joining a call in a room with your users can use your bandwidth.
        </small>
      </span>
    </label>
    <label class="check">
      <input type="checkbox" bind:checked={mediaProxy} />
      <span>
        Send audio and video through Caddy
        <small>
          Only for a Caddy with the <a href="https://github.com/mholt/caddy-l4" target="_blank" rel="noreferrer">caddy-l4</a> plugin.
          LiveKit then gives up the two media ports and the <a href="#proxy">Proxy page</a> adds a <code>layer4</code> block
          for them. Save this first, then publish both ports on Caddy's container and paste the new config. Calls don't connect
          until that's done. To go back, take the ports off Caddy before you turn this off.
        </small>
      </span>
    </label>
    <button onclick={() => runJob(put('/api/calls', body()))} disabled={job?.state === 'running'}>
      {info.enabled ? 'Save and restart calls' : 'Save'}
    </button>
  </div>

  {#if job}<JobLog {job} />{/if}
{/if}

<style>
  .small { font-size: 13px; }
  .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(200px, 1fr)); gap: 0 16px; }
  .tests { list-style: none; padding: 0; margin: 14px 0 0; }
  .tests li { display: flex; flex-direction: column; gap: 2px; padding: 8px 0; border-top: 1px solid var(--line, #333); }
  .tests li.ok strong { color: var(--good, #5c5); }
  .tests li.bad strong { color: var(--bad, #e55); }
  .row + .tests { margin-top: 14px; }
</style>
