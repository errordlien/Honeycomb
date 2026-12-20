<script lang="ts">
  import { post } from '../lib/api';
  let { onchange }: { onchange: () => void } = $props();
  let password = $state('');
  let error = $state('');
  let busy = $state(false);

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      await post('/api/login', { password });
      onchange();
    } catch (err) {
      error = (err as Error).message;
    } finally {
      busy = false;
    }
  }
</script>

<form class="card narrow" onsubmit={submit}>
  <h1>Sign in</h1>
  <label>
    <span>Admin password</span>
    <input type="password" bind:value={password} autocomplete="current-password" required />
  </label>
  {#if error}<p class="error">{error}</p>{/if}
  <button class="primary" disabled={busy}>Sign in</button>
</form>

<style>
  .narrow { max-width: 420px; margin: 40px auto; }
</style>
