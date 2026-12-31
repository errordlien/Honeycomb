<script lang="ts">
  import { onMount } from 'svelte';
  import { get, post } from './api';

  let info = $state<{ enabled: boolean; botId: string } | null>(null);
  let error = $state('');
  let opening = $state(false);

  async function open() {
    opening = true;
    error = '';
    try {
      location.href = (await post<{ url: string }>('/api/me/swarm/open')).url;
    } catch (e) {
      error = (e as Error).message;
      opening = false;
    }
  }

  onMount(async () => {
    try {
      info = await get('/api/me/swarm');
    } catch (e) {
      error = (e as Error).message;
    }
  });
</script>

{#if info?.enabled || error}
  <div class="card">
    <h2>Your assistant</h2>
    {#if info?.enabled}
      <p class="muted">
        Swarm answers you in a chat, and can do things at set times and message you about them. Open your page to add a
        model and connect tools. It then starts a chat with you in Nectar, or you can write to <code>{info.botId}</code>.
      </p>
      <p class="muted">That chat is end-to-end encrypted. On your page you pick whether your devices or this server keep the key to what
        the assistant saves. While it's running and unlocked, whoever has full control of the server could still get at it.</p>
      <button class="primary" onclick={open} disabled={opening}>{opening ? 'Opening…' : 'Open my Swarm page'}</button>
    {/if}
    {#if error}<p class="error">{error}</p>{/if}
  </div>
{/if}
