<script lang="ts">
  import { onMount } from 'svelte';
  import { followJob, get, post, put, type AuthInfo, type Job, type Provider, type Settings } from '../lib/api';
  import { ulid } from '../lib/ulid';
  import JobLog from '../lib/JobLog.svelte';

  type Row = Provider & { clientSecret: string; test?: { ok: boolean; errors: string[]; warnings: string[] } | null };

  let info = $state<AuthInfo | null>(null);
  let settings = $state<Settings | null>(null);
  let publicUrl = $state('');
  let hostPort = $state(8090);
  let passwords = $state(true);
  let honeycombUrl = $state('');
  let providers = $state<Row[]>([]);
  let job = $state<Job | null>(null);
  let error = $state('');
  let saved = $state('');
  let confirmMove = $state(false);

  const brands = ['', 'google', 'github', 'gitlab', 'apple', 'facebook', 'discord', 'twitter'];

  async function load() {
    try {
      [info, settings] = await Promise.all([get<AuthInfo>('/api/auth'), get<Settings>('/api/settings')]);
      publicUrl = info.publicUrl || (settings.serverName ? `https://auth.${settings.serverName}/` : '');
      hostPort = info.hostPort;
      passwords = info.passwords;
      honeycombUrl = info.honeycombUrl;
      providers = info.providers.map((p) => ({ ...p, clientSecret: '', test: null }));
      error = '';
    } catch (e) {
      error = (e as Error).message;
    }
  }

  function addProvider() {
    providers.push({
      id: ulid(),
      enabled: true,
      name: 'Authentik',
      brand: '',
      issuer: '',
      clientId: '',
      clientSecret: '',
      authMethod: 'client_secret_basic',
      scope: 'openid profile email',
      usernameClaim: 'preferred_username',
      linkExisting: false,
      synapseIdpId: '',
      test: null,
    });
  }

  function body() {
    return {
      publicUrl,
      hostPort: Number(hostPort),
      passwords,
      honeycombUrl,
      providers: providers.map(({ test: _t, ...p }) => p),
    };
  }

  function redirect(id: string) {
    const base = (publicUrl || 'https://auth.example.com/').replace(/\/?$/, '/');
    return `${base}upstream/callback/${id}`;
  }

  async function test(p: Row) {
    p.test = null;
    try {
      p.test = await post('/api/auth/test-provider', { issuer: p.issuer, authMethod: p.authMethod });
    } catch (e) {
      p.test = { ok: false, errors: [(e as Error).message], warnings: [] };
    }
  }

  async function run(path: string, method: 'POST' | 'PUT') {
    error = '';
    saved = '';
    try {
      const res = await (method === 'POST' ? post : put)<{ job?: Job; saved?: boolean }>(path, body());
      if (res.saved) {
        saved = 'Saved. Nothing changes until sign-in moves to MAS.';
        await load();
        return;
      }
      if (res.job) {
        const done = await followJob(res.job.id, (j) => (job = j));
        if (done.state === 'succeeded') await load();
      }
    } catch (e) {
      error = (e as Error).message;
    }
  }

  onMount(load);
</script>

<h1>Sign-in</h1>
<p class="muted">
  Matrix Authentication Service (MAS) signs people in to your server, with a password kept in MAS, with an outside
  provider such as Authentik, Google or GitHub, or both. Apps like Nectar and Element X use it to sign in, and each
  person can see and sign out their devices at the sign-in address.
</p>

{#if error}<div class="notice bad">{error}</div>{/if}
{#if saved}<div class="notice good">{saved}</div>{/if}

{#if info && settings}
  <div class="card">
    <div class="row">
      <h2 class="grow">Status</h2>
      {#if info.enabled}
        <span class={['pill', info.health === 'healthy' ? 'good' : 'bad']}>{info.state}{info.health ? ` · ${info.health}` : ''}</span>
      {:else}
        <span class="pill warn">Synapse handles sign-in (MAS is off)</span>
      {/if}
    </div>
    {#if info.enabled}
      <p class="muted">
        Sign-in goes through MAS at <a href={info.publicUrl} target="_blank" rel="noreferrer">{info.publicUrl}</a>.
        Open sign-up and invite tokens on the <a href="#settings">Settings</a> page apply to password accounts in MAS.
      </p>
    {:else}
      <p class="muted">
        Moving sign-in to MAS copies every account, password and signed-in device from Synapse, so nobody has to sign in
        again. Synapse stops for about a minute while that happens. It's one-way: once accounts live in MAS, Synapse can't
        take them back.
      </p>
    {/if}
  </div>

  <div class="card">
    <h2>Address</h2>
    <label>
      <span>Sign-in address</span>
      <input type="url" bind:value={publicUrl} placeholder={`https://auth.${settings.serverName}/`} spellcheck="false" />
      <small>
        Its own hostname, pointed at this server in DNS and in your reverse proxy. The
        <a href="#proxy">Proxy page</a> has the lines to add once this is saved.
      </small>
    </label>
    <label>
      <span>Host port</span>
      <input type="number" min="0" max="65535" bind:value={hostPort} />
      <small>Only opened when the proxy goes through the server's address (see <a href="#settings">Settings</a>). 0 never opens it.</small>
    </label>
    <label class="check">
      <input type="checkbox" bind:checked={passwords} />
      <span>
        Passwords
        <small>People can sign in with a username and password kept in MAS. Turn this off to only allow the providers below.</small>
      </span>
    </label>
  </div>

  <div class="card">
    <div class="row">
      <h2 class="grow">Providers</h2>
      <button onclick={addProvider}>Add a provider</button>
    </div>
    {#if providers.length === 0}
      <p class="muted">No outside providers. Add one to let people sign in with an account they already have, like Authentik.</p>
    {/if}
    {#each providers as p, i (p.id)}
      <div class="provider">
        <div class="row">
          <h3 class="grow">{p.name || 'New provider'}</h3>
          <label class="check inline"><input type="checkbox" bind:checked={p.enabled} /><span>On</span></label>
          <button class="danger" onclick={() => providers.splice(i, 1)}>Remove</button>
        </div>
        {#if info.imported[p.id]}
          <div class="notice">
            Filled in from the settings Synapse signs people in with now, so accounts already linked stay linked. In the
            application you already have at the provider, add this redirect address next to the old one:
            <code class="copy">{redirect(p.id)}</code>
            {#each info.imported[p.id] as note}<p class="small">{note}</p>{/each}
          </div>
        {:else}
          <div class="notice">
            In the provider, create an OAuth2/OpenID application with this redirect address:
            <code class="copy">{redirect(p.id)}</code>
          </div>
        {/if}
        <div class="grid">
          <label><span>Button name</span><input type="text" bind:value={p.name} /></label>
          <label>
            <span>Icon</span>
            <select bind:value={p.brand}>
              {#each brands as b}<option value={b}>{b || 'None'}</option>{/each}
            </select>
          </label>
        </div>
        <label>
          <span>Issuer</span>
          <input type="url" bind:value={p.issuer} placeholder="https://sso.example.com/application/o/matrix/" spellcheck="false" />
          <small>In Authentik, the provider's "OpenID Configuration Issuer", including the trailing slash.</small>
        </label>
        <div class="grid">
          <label><span>Client ID</span><input type="text" bind:value={p.clientId} spellcheck="false" /></label>
          <label>
            <span>Client secret</span>
            <input
              type="password"
              bind:value={p.clientSecret}
              autocomplete="new-password"
              placeholder={info.hasSecret[p.id] ? 'Stored. Leave empty to keep it.' : ''}
            />
          </label>
        </div>
        <details>
          <summary>More options</summary>
          <div class="grid">
            <label>
              <span>Client authentication</span>
              <select bind:value={p.authMethod}>
                <option value="client_secret_basic">client_secret_basic</option>
                <option value="client_secret_post">client_secret_post</option>
                <option value="none">none (public client)</option>
              </select>
            </label>
            <label><span>Scopes</span><input type="text" bind:value={p.scope} spellcheck="false" /></label>
            <label>
              <span>Username from claim</span>
              <input type="text" bind:value={p.usernameClaim} spellcheck="false" />
              <small>Becomes the Matrix username (@name:{settings.serverName}).</small>
            </label>
            <label>
              <span>Synapse provider ID</span>
              <input type="text" bind:value={p.synapseIdpId} placeholder="oidc-authentik" spellcheck="false" />
              <small>Only if Synapse already had this provider; keeps those accounts linked.</small>
            </label>
          </div>
          <label class="check">
            <input type="checkbox" bind:checked={p.linkExisting} />
            <span>
              Sign in to existing accounts with the same username
              <small>Only turn this on if the provider controls usernames, so nobody can pick someone else's.</small>
            </span>
          </label>
        </details>
        <div class="row">
          <button onclick={() => test(p)} disabled={!p.issuer}>Test the issuer</button>
          {#if p.test}
            {#if p.test.ok}<span class="pill good">Found it</span>{:else}<span class="pill bad">Problem</span>{/if}
          {/if}
        </div>
        {#if p.test}
          {#each p.test.errors as e}<p class="error small">{e}</p>{/each}
          {#each p.test.warnings as w}<p class="muted small">{w}</p>{/each}
        {/if}
      </div>
    {/each}
  </div>

  <div class="card">
    <h2>Signing in to Honeycomb</h2>
    <p class="muted">
      Once sign-in goes through MAS, you can sign in to this admin page with your Matrix account
      {settings.adminUser ? `(${settings.adminUser})` : '(set it on the Bridges page)'} as well as with the admin password.
      The admin password is a permanent local login: it never goes through MAS or a provider, so you can always get in
      to fix things, even when they're down.
    </p>
    <label>
      <span>Honeycomb's address</span>
      <input type="url" bind:value={honeycombUrl} placeholder={location.origin + '/'} spellcheck="false" />
      <small>
        The address you open this page at. MAS only sends you back to this exact address. If it's empty, only the admin password works here, and nobody else can reach My
        account for their bridges and AI keys.
      </small>
    </label>
    {#if !honeycombUrl}
      <button onclick={() => (honeycombUrl = location.origin + '/')}>Use {location.origin}/</button>
    {/if}
  </div>

  <div class="card">
    {#if info.enabled}
      <div class="row">
        <button class="primary" onclick={() => run('/api/auth', 'PUT')} disabled={job?.state === 'running'}>Save and restart MAS</button>
        <span class="muted small">Checked with mas-cli first; if MAS doesn't come back healthy, the change is undone.</span>
      </div>
    {:else}
      <div class="row">
        <button onclick={() => run('/api/auth', 'PUT')} disabled={job?.state === 'running'}>Save for later</button>
        <button class="primary" onclick={() => (confirmMove = true)} disabled={job?.state === 'running' || !publicUrl}>Move sign-in to MAS…</button>
      </div>
      {#if confirmMove}
        <div class="notice">
          <p>
            Before you start: point <strong>{publicUrl}</strong> at this server and add the sign-in lines from the
            <a href="#proxy">Proxy page</a> to your reverse proxy, or apps won't reach the sign-in page afterwards.
          </p>
          {#if !honeycombUrl}
            <p>
              <strong>Honeycomb's address is empty.</strong> After the move, only the admin can sign in to Honeycomb until
              it's set.
            </p>
          {/if}
          <p>Synapse stops for about a minute. Accounts, passwords and devices are copied to MAS. This can't be undone.</p>
          <div class="row">
            <button class="primary" onclick={() => { confirmMove = false; run('/api/auth/enable', 'POST'); }}>Move sign-in to MAS</button>
            <button onclick={() => (confirmMove = false)}>Not yet</button>
          </div>
        </div>
      {/if}
    {/if}
    {#if job}<JobLog {job} />{/if}
  </div>
{/if}

<style>
  .provider { border-top: 1px solid var(--line); padding-top: 14px; margin-top: 14px; }
  .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(240px, 1fr)); gap: 0 16px; }
  h3 { margin: 0; }
  label.inline { margin: 0; }
  code.copy { display: block; margin-top: 6px; user-select: all; word-break: break-all; }
  details { margin-bottom: 12px; }
  summary { cursor: pointer; color: var(--muted); margin-bottom: 10px; }
  .small { font-size: 13px; margin: 4px 0; }
</style>
