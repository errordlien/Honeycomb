<script lang="ts">
  import { post } from '../lib/api';
  let {
    onchange,
    masLogin = false,
    portalMas = false,
    portalClosed = false,
    installed = true,
  }: { onchange: () => void; masLogin?: boolean; portalMas?: boolean; portalClosed?: boolean; installed?: boolean } = $props();
  let password = $state('');
  let error = $state('');
  let busy = $state(false);

  let username = $state('');
  let userPassword = $state('');
  let userError = $state('');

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

  async function submitUser(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    userError = '';
    try {
      await post('/api/me/login', { username, password: userPassword });
      location.hash = '#me';
      onchange();
    } catch (err) {
      userError = (err as Error).message;
    } finally {
      busy = false;
    }
  }
</script>

<div class="narrow">
  {#if !installed}
    <!-- Nobody but the admin can sign in before the server exists. -->
  {:else if portalMas}
    <div class="card">
      <h1>Sign in</h1>
      <a class="button primary wide" href="/api/auth/login">Sign in with your Matrix account</a>
      <p class="muted small">
        {masLogin ? 'The admin gets the admin side; everyone else gets their own page to connect bridges.' : 'Connect your bridges and see your devices.'}
      </p>
    </div>
  {:else if portalClosed}
    <div class="card">
      <h1>Sign in</h1>
      <p>
        Signing in here with a Matrix account isn't set up yet. The admin turns it on by setting Honeycomb's address on
        the Sign-in page.
      </p>
      <p class="muted small">Until then, the admin can sign in below. Their own bridges and AI keys are under My account.</p>
    </div>
  {:else}
    <form class="card" onsubmit={submitUser}>
      <h1>Sign in</h1>
      <p class="muted small">With your Matrix account, to connect your bridges and see your devices.</p>
      <label><span>Username</span><input type="text" bind:value={username} autocomplete="username" spellcheck="false" required /></label>
      <label><span>Password</span><input type="password" bind:value={userPassword} autocomplete="current-password" required /></label>
      {#if userError}<p class="error">{userError}</p>{/if}
      <button class="primary" disabled={busy}>Sign in</button>
    </form>
  {/if}

  <form class="card" onsubmit={submit}>
    <h2>{installed ? 'Admin' : 'Sign in to set up Honeycomb'}</h2>
    <label>
      <span>Admin password</span>
      <input type="password" bind:value={password} autocomplete="current-password" required />
    </label>
    {#if error}<p class="error">{error}</p>{/if}
    <button disabled={busy}>Sign in as admin</button>
  </form>
</div>

<style>
  .wide { display: block; text-align: center; margin-bottom: 10px; }
  .small { font-size: 13px; }
  .narrow { max-width: 420px; margin: 40px auto; }
</style>
