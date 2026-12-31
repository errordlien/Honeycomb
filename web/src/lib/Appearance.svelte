<script lang="ts">
  import { theme, type Theme } from './theme.svelte';

  let error = $state('');

  async function pick(e: Event) {
    error = '';
    try {
      await theme.choose((e.currentTarget as HTMLSelectElement).value as Theme);
    } catch (err) {
      error = `This browser uses it, but your other apps didn't get it: ${(err as Error).message}`;
    }
  }
</script>

<div class="card">
  <h2>Appearance</h2>
  <label>
    <span>Theme</span>
    <select value={theme.current} onchange={pick}>
      <option value="system">Follow this device</option>
      <option value="light">Light</option>
      <option value="dark">Dark</option>
    </select>
    <small>
      {theme.synced
        ? 'Kept in your Matrix account, so Nectar and your other Hive apps use it too.'
        : 'Only for this browser. It can follow you to other apps once the server has a bridge.'}
    </small>
  </label>
  {#if error}<p class="error">{error}</p>{/if}
</div>
