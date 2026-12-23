<script lang="ts">
  import { versionName, type BridgeInstance, type VersionStatus } from './api';

  let { bridge, versions, checks, busy, onsave }: {
    bridge: BridgeInstance;
    versions: string[];
    checks: VersionStatus;
    busy: boolean;
    onsave: (version: string) => void;
  } = $props();

  const current = () => (bridge.pinned ? bridge.versionId : '');
  let picked = $state(current());
  // The running version can be older than the ones listed.
  let choices = $derived(
    bridge.versionId && !versions.includes(bridge.versionId) ? [...versions, bridge.versionId] : versions,
  );
  let moves = $derived(picked === '' ? bridge.update === 'custom' || versionName(bridge.newest) !== versionName(bridge.version) : picked !== bridge.versionId);
  let older = $derived(picked !== '' && choices.indexOf(picked) > choices.indexOf(bridge.versionId) && choices.includes(bridge.versionId));
</script>

<div class="version">
  <label>
    <span>Version</span>
    <select bind:value={picked}>
      <option value="">Newest, and keep it up to date</option>
      {#each choices as v (v)}
        <option value={v}>Pin to {versionName(v)}{v === bridge.versionId ? ' (running now)' : ''}</option>
      {/each}
    </select>
    <small>
      {#if picked === ''}
        {checks.on
          ? 'New releases from mautrix go in overnight, after a backup. If one doesn\'t start, the bridge goes back to the version it had.'
          : 'Checking for new versions is turned off (HONEYCOMB_UPDATE_CHECK=off), so updates wait on the Updates page.'}
      {:else}
        It stays on this version until you change it. mautrix only supports the newest release, and networks do break old ones.
      {/if}
    </small>
  </label>
  {#if older}
    <p class="warnline small">
      This is older than the running version. The bridge may refuse to start if the newer one has changed its database;
      Honeycomb then goes back to {versionName(bridge.version)}.
    </p>
  {/if}
  {#if checks.error}<p class="warnline small">{checks.error}</p>{/if}
  <button class="primary" onclick={() => onsave(picked)} disabled={busy || (picked === current() && !(picked === '' && moves))}>
    {moves ? 'Back up and switch' : 'Save'}
  </button>
</div>

<style>
  .version { padding: 8px 0 14px; max-width: 560px; }
  .small { font-size: 13px; }
  .warnline { color: var(--warn); }
</style>
