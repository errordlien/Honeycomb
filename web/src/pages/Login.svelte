<script lang="ts">
  import { post } from '../lib/api';
  let { onchange, masLogin = false }: { onchange: () => void; masLogin?: boolean } = $props();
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
  {#if masLogin}
    <a class="button primary wide" href="/api/auth/login">Sign in with your Matrix account</a>
    <p class="muted or">or use the admin password</p>
  {/if}
  <label>
    <span>Admin password</span>
    <input type="password" bind:value={password} autocomplete="current-password" required />
  </label>
  {#if error}<p class="error">{error}</p>{/if}
  <button class={masLogin ? '' : 'primary'} disabled={busy}>Sign in</button>
</form>

<style>
  .wide { display: block; text-align: center; }
  .or { text-align: center; margin: 14px 0; font-size: 13px; }
  .narrow { max-width: 420px; margin: 40px auto; }
</style>
