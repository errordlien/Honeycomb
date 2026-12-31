<script lang="ts">
  import { onMount } from 'svelte';
  import { get, settingKeys, type Settings, type State } from './api';
  let {
    settings = $bindable(),
    overridden = [],
    initial = false,
  }: { settings: Settings; overridden?: string[]; initial?: boolean } = $props();

  let peer = $state('');
  let client = $state('');
  onMount(async () => {
    if (initial) return;
    const s = await get<State>('/api/state').catch(() => null);
    peer = s?.peer ?? '';
    client = s?.client ?? '';
  });

  // A form field is overridden when its YAML key (or a child of it) was
  // changed in Advanced; the override wins over the form.
  function over(field: string): boolean {
    const key = settingKeys[field];
    return !!key && overridden.some((p) => p === key || p.startsWith(key + '.') || p === key + ' (removed)');
  }
</script>

{#snippet overrideNote(field: string)}
  {#if over(field)}
    <small class="override">Overridden in Advanced, so this field has no effect until that override is removed.</small>
  {/if}
{/snippet}

<section>
  <h2>Server</h2>
  <label>
    <span>Server name</span>
    <input type="text" bind:value={settings.serverName} placeholder="example.com" disabled={!initial} required />
    <small>The part after the colon in user IDs, like @you:<strong>{settings.serverName || 'example.com'}</strong>. It can't be changed after setup.</small>
  </label>
  <label>
    <span>Public address</span>
    <input type="url" bind:value={settings.publicBaseUrl} placeholder="https://matrix.example.com/" required />
    <small>Where apps like Nectar reach the server through your reverse proxy. Usually a matrix. subdomain.</small>
  </label>
  <label>
    <span>Admin contact (optional)</span>
    <input type="text" bind:value={settings.synapse.adminContact} placeholder="mailto:you@example.com" />
    {@render overrideNote('adminContact')}
  </label>
</section>

<section>
  <h2>Sign-up</h2>
  <label class="check">
    <input type="checkbox" bind:checked={settings.registration.open} />
    <span>Let people create accounts on this server
      <small>Off means only you can create accounts, from the admin tools.</small>
      {@render overrideNote('open')}
    </span>
  </label>
  {#if settings.registration.open}
    <label class="check">
      <input type="checkbox" bind:checked={settings.registration.requireToken} />
      <span>Require an invite token
        <small>Strongly recommended. Open servers without tokens attract spam accounts within days.</small>
        {@render overrideNote('requireToken')}
      </span>
    </label>
  {/if}
</section>

<section>
  <h2>Features</h2>
  <label class="check">
    <input type="checkbox" bind:checked={settings.synapse.federation} />
    <span>Federation
      <small>Talk to people on other Matrix servers. Turn off for a private, closed server.</small>
      {@render overrideNote('federation')}
    </span>
  </label>
  <label class="check">
    <input type="checkbox" bind:checked={settings.synapse.scheduledSend} />
    <span>Scheduled messages
      <small>Lets Nectar's send-later deliver from the server, up to 30 days ahead, even when your phone is off.</small>
      {@render overrideNote('scheduledSend')}
    </span>
  </label>
  <label class="check">
    <input type="checkbox" bind:checked={settings.synapse.urlPreviews} />
    <span>Link previews
      <small>The server fetches links to show a preview. Private network addresses are always blocked.</small>
      {@render overrideNote('urlPreviews')}
    </span>
  </label>
  <label class="check">
    <input type="checkbox" bind:checked={settings.synapse.presence} />
    <span>Online status
      <small>Show when people are online. Uses noticeably more CPU on busy servers.</small>
      {@render overrideNote('presence')}
    </span>
  </label>
  <label>
    <span>Largest upload (MB)</span>
    <input type="number" min="1" max="10240" bind:value={settings.synapse.maxUploadMb} />
    {@render overrideNote('maxUploadMb')}
  </label>
</section>

<section>
  <h2>Host</h2>
  <div class="grid">
    <label>
      <span>Synapse port on this machine</span>
      <input type="number" min="0" max="65535" bind:value={settings.synapse.hostPort} />
      <small>Only needed when your proxy goes through the server's address (see Server address for the proxy). 0 doesn't open the port, so only containers reach Synapse.</small>
    </label>
    <label>
      <span>Reverse proxy</span>
      <select bind:value={settings.proxy.kind}>
        <option value="caddy">Caddy</option>
        <option value="nginx">nginx</option>
        <option value="traefik">Traefik</option>
        <option value="none">Something else</option>
      </select>
    </label>
    <label>
      <span>Server address for the proxy (optional)</span>
      <input type="text" bind:value={settings.proxy.upstream} placeholder="192.168.1.10" spellcheck="false" />
      <small>
        Leave empty when your proxy runs in Docker on this machine: its config then goes straight to the containers. Enter this
        server's LAN address if the proxy runs somewhere else or can't join Honeycomb's Docker network. Its config then uses
        the ports on this machine.
      </small>
    </label>
    {#if !initial}
      <label>
        <span>Your proxy's address (optional)</span>
        <input type="text" bind:value={settings.proxy.trusted} placeholder="172.18.0.5" />
        <small>
          When set, failed sign-ins are counted per visitor rather than for everyone behind the proxy together. Browsers you've
          signed in from before always have their own count. Only enter
          your own proxy's address, and not Docker's own (it usually ends in .0.1), which other visitors can arrive from too. {#if peer}Your visit now came to Honeycomb from <code>{peer}</code>{client && client !== peer ? `, for ${client}` : ''}.{/if}
        </small>
      </label>
    {/if}
    <label>
      <span>File owner user ID</span>
      <input type="number" min="0" bind:value={settings.host.uid} />
      <small>Unraid uses 99 (nobody).</small>
    </label>
    <label>
      <span>File owner group ID</span>
      <input type="number" min="0" bind:value={settings.host.gid} />
      <small>Unraid uses 100 (users).</small>
    </label>
  </div>
</section>

<style>
  section { margin-bottom: 22px; }
  .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(230px, 1fr)); gap: 0 16px; }
  .override { color: var(--warn) !important; }
</style>
