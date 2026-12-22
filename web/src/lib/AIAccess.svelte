<script lang="ts">
  import { onMount } from 'svelte';
  import { get, post, type AIKey, type MyAI } from './api';

  let ai = $state<MyAI | null>(null);
  let error = $state('');
  let busy = $state(false);
  let name = $state('');
  let canSend = $state(false);
  let newKey = $state('');
  let copied = $state('');
  let recoveryKey = $state('');
  let help = $state('claude');

  const sentence = (t: string) => t.charAt(0).toUpperCase() + t.slice(1) + (/[.!?]$/.test(t) ? '' : '.');

  async function load() {
    try {
      ai = await get<MyAI>('/api/me/ai');
    } catch (e) {
      error = sentence((e as Error).message);
    }
  }

  async function run(action: () => Promise<unknown>) {
    busy = true;
    error = '';
    try {
      await action();
      await load();
      return true;
    } catch (e) {
      error = sentence((e as Error).message);
      return false;
    } finally {
      busy = false;
    }
  }

  async function create(e: Event) {
    e.preventDefault();
    newKey = '';
    await run(async () => {
      newKey = (await post<{ key: string }>('/api/me/ai/keys', { name, canSend })).key;
      name = '';
    });
  }

  async function remove(k: AIKey) {
    const last = ai?.keys.length === 1 && ai.encrypted;
    if (!confirm(`Delete the key "${k.name}"? Assistants using it stop working at once.${last ? " It's your last key, so your encrypted chats are closed too." : ''}`)) return;
    if (await run(() => post(`/api/me/ai/keys/${encodeURIComponent(k.id)}/delete`))) newKey = '';
  }

  async function openEncrypted(e: Event) {
    e.preventDefault();
    if (await run(() => post('/api/me/ai/encryption', { recoveryKey }))) recoveryKey = '';
  }

  async function copy(text: string, what: string) {
    // Browsers only offer the clipboard on https pages; the text can still
    // be selected by hand.
    try {
      await navigator.clipboard.writeText(text);
      copied = what;
      setTimeout(() => (copied = ''), 1500);
    } catch {
      copied = '';
      error = "This browser won't copy from a page without https. Select the text and copy it yourself.";
    }
  }

  const day = (t: string) => new Date(t).toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: 'numeric' });

  onMount(load);
</script>

{#if ai?.enabled || ai?.keys.length || error}
  <div class="card">
    <h2>AI access</h2>
    {#if error}<div class="notice bad">{error}</div>{/if}
    {#if ai && !ai.enabled}
      <div class="notice">The admin has turned AI access off. Your keys don't work until it's back on.</div>
    {/if}
    {#if ai}
      <p class="muted">
        Connect ChatGPT, Claude, Lumo or another assistant to your chats. Each assistant gets a key, and a key only reaches
        your own chats. Whatever an assistant reads goes to the company that runs it, including what other people wrote to you.
      </p>

      {#if ai.problem}
        <div class="notice bad">
          <p>{sentence(ai.problem)}</p>
          {#if ai.ended}
            <button onclick={() => run(() => post('/api/me/ai/reconnect'))} disabled={busy}>Reconnect</button>
            <span class="small">Your API keys keep working. Encrypted chats need your recovery key again.</span>
          {:else}
            <button onclick={load} disabled={busy}>Check again</button>
          {/if}
        </div>
      {/if}

      {#if newKey}
        <div class="notice good">
          <label>
            <span>Your new API key</span>
            <div class="row">
              <input class="grow key" type="text" readonly value={newKey} onfocus={(e) => e.currentTarget.select()} />
              <button onclick={() => copy(newKey, 'key')}>{copied === 'key' ? 'Copied' : 'Copy'}</button>
            </div>
            <small>Copy it now, it isn't shown again. Treat it like a password.</small>
          </label>
        </div>
      {/if}

      {#if ai.keys.length}
        <table>
          <tbody>
            {#each ai.keys as k (k.id)}
              <tr>
                <td>
                  <strong>{k.name}</strong> <span class="pill">{k.canSend ? 'Read and send' : 'Read only'}</span>
                  <div class="muted small">{k.hint}{#if k.apps?.length}{' · signed in: '}{k.apps.join(', ')}{/if}</div>
                </td>
                <td class="small">
                  {k.lastUsed ? `Last used ${day(k.lastUsed)}` : 'Never used'}
                  <div class="muted">Made {day(k.created)}</div>
                </td>
                <td class="actions"><button class="danger" onclick={() => remove(k)} disabled={busy}>Delete</button></td>
              </tr>
            {/each}
          </tbody>
        </table>
      {/if}

      {#if ai.enabled}
        <form onsubmit={create}>
          <h3>New key</h3>
          <label>
            <span>Name</span>
            <input type="text" bind:value={name} maxlength="60" placeholder="Claude" required />
          </label>
          <label class="check">
            <input type="checkbox" bind:checked={canSend} />
            <span>Let it send messages <small>Messages go out as you. Off: the assistant can only read.</small></span>
          </label>
          <button class={ai.keys.length ? '' : 'primary'} disabled={busy || !name.trim()}>Make a key</button>
        </form>
      {/if}

      {#if ai.enabled && ai.keys.length && ai.connected}
        <section>
          <h3>
            Encrypted chats
            <span class={['pill', ai.encrypted && !ai.outdated ? 'good' : 'warn']}>{ai.outdated ? 'Needs your recovery key' : ai.encrypted ? 'Open' : 'Closed'}</span>
          </h3>
          {#if ai.encrypted && !ai.outdated}
            <p class="muted">
              Assistants can read your encrypted and bridged chats{ai.history
                ? ', older messages too.'
                : '. Your account has no key backup, so only messages from now on can be read.'}
              Deleting your last key closes them again.
            </p>
          {:else}
            {#if ai.outdated}
              <p>You've reset your encryption or key backup since you opened these chats. Enter your current recovery key to fix it.</p>
            {/if}
            <p class="muted">
              Bridged chats like WhatsApp and Signal are encrypted, and so are most private chats. To let assistants read
              them, enter the recovery key you saved when you set up Nectar or Element. It's used once and not stored, but
              from then on this server holds the keys to your encrypted messages, so only do it if you trust whoever runs it.
            </p>
            <form onsubmit={openEncrypted}>
              <label>
                <span>Recovery key</span>
                <input type="password" bind:value={recoveryKey} autocomplete="off" spellcheck="false" placeholder="EsT…" />
              </label>
              {#if !window.isSecureContext}
                <div class="notice bad">This page isn't on https, so others on your network could see the key as you send it. Open Honeycomb over https first if you can.</div>
              {/if}
              <button disabled={busy || !recoveryKey.trim()}>{busy ? 'Working…' : 'Open encrypted chats'}</button>
            </form>
          {/if}
        </section>
      {/if}

      {#if ai.enabled && ai.keys.length}
        <section>
          <h3>Connect an assistant</h3>
          <label>
            <span>Address</span>
            <div class="row">
              <input class="grow key" type="text" readonly value={ai.url} onfocus={(e) => e.currentTarget.select()} />
              <button onclick={() => copy(ai!.url, 'url')}>{copied === 'url' ? 'Copied' : 'Copy'}</button>
            </div>
          </label>
          <div class="row tabs">
            {#each [['claude', 'Claude'], ['chatgpt', 'ChatGPT'], ['lumo', 'Lumo'], ['other', 'Other']] as [id, label]}
              <button class={{ active: help === id }} onclick={() => (help = id)}>{label}</button>
            {/each}
          </div>
          {#if help === 'claude'}
            <ol>
              <li>In Claude, open the connector settings and add a custom connector with the address above.</li>
              <li>Press Connect. A Honeycomb page opens: paste your API key there.</li>
            </ol>
          {:else if help === 'chatgpt'}
            <ol>
              <li>On the web, turn on developer mode in ChatGPT's settings. Which plans have it changes, so check yours.</li>
              <li>Add an app with the address above and OAuth sign-in. ChatGPT has no field for an API key.</li>
              <li>A Honeycomb page opens when you connect: paste your API key there.</li>
            </ol>
          {:else if help === 'lumo'}
            <ol>
              <li>Use the Lumo desktop app; Lumo on the web and on phones has no connectors.</li>
              <li>Add an MCP server with the address above. If Lumo asks for a header, use <code>Authorization: Bearer</code> and your key.</li>
              <li>
                Lumo runs actions without asking by default. Set <code>send_message</code> to ask you first, or use a
                read-only key.
              </li>
            </ol>
          {:else}
            <p>
              Any app that speaks MCP over HTTP works. Send your key as <code>Authorization: Bearer hny_…</code> or
              <code>X-API-Key: hny_…</code>, or let the app open the sign-in page.
            </p>
          {/if}
        </section>
      {/if}
    {/if}
  </div>
{/if}

<style>
  .small { font-size: 13px; }
  h3 { font-size: 1rem; }
  form, section { border-top: 1px solid var(--line); padding-top: 16px; margin-top: 16px; }
  section form { border: none; padding: 0; margin: 0; }
  .row input { width: auto; min-width: 0; }
  .key { font-family: 'JetBrains Mono', ui-monospace, Menlo, monospace; font-size: 13px; }
  .notice label { margin: 0; }
  .tabs { gap: 6px; margin-bottom: 12px; }
  .tabs button { padding: 5px 12px; font-size: 13px; }
  .tabs button.active { border-color: var(--honey); }
  ol { margin: 0; padding-left: 22px; }
  li { margin-bottom: 6px; }
  table { width: 100%; border-collapse: collapse; }
  td { padding: 10px 8px; border-top: 1px solid var(--line); vertical-align: top; }
  .actions { text-align: right; }
  .actions button { padding: 5px 10px; font-size: 13px; }
</style>
