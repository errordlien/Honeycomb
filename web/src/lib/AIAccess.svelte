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
  // Keys made since the chats were opened, or before they ever were.
  let closed = $derived(ai?.keys.filter((k) => !k.encrypted) ?? []);
  let asking = $derived(['waiting', 'compare', 'confirmed', 'finishing'].includes(ai?.approval?.state ?? ''));

  // Follow a request to another device until it ends.
  $effect(() => {
    if (!asking) return;
    const t = setInterval(load, 1500);
    return () => clearInterval(t);
  });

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

  const confirmEmoji = (same: boolean) => run(() => post('/api/me/ai/approval/confirm', { same }));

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
            <span class="small">Your API keys keep working. Encrypted chats have to be opened again.</span>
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
                  {#if k.encrypted}<span class="pill good">Encrypted chats</span>{/if}
                  <div class="muted small">{k.hint}{#if k.apps?.length}{' · signed in: '}{k.apps.join(', ')}{/if}</div>
                  {#if k.problem}<div class="bad small">{sentence(k.problem)}</div>{/if}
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
            <span class={['pill', ai.encrypted && !ai.outdated ? 'good' : 'warn']}>{ai.outdated ? 'Needs opening again' : ai.encrypted ? 'Open' : 'Closed'}</span>
          </h3>
          {#if ai.encrypted && !ai.outdated}
            <p class="muted">
              Assistants can read your encrypted and bridged chats{ai.history
                ? ', older messages too.'
                : ', but only messages from after you opened them. For older ones, open them again with your recovery key, if your account has a key backup.'}
              What opens them is locked with your API keys, and this server doesn't have those, so it can only read your
              messages while an assistant is connected and for 15 minutes after.
            </p>
          {/if}
          {#if ai.outdated}
            <p>You've reset your encryption or key backup since you opened these chats. Open them again to fix it.</p>
          {/if}
          {#if asking}
            <div class="notice">
              {#if ai.approval?.state === 'waiting'}
                <p>Open Nectar or Element on a phone or computer where you're signed in, and accept the verification request from "Honeycomb AI access".</p>
              {:else if ai.approval?.state === 'compare'}
                <p>Does your other device show the same emoji, in the same order?</p>
                <div class="emoji">
                  {#each ai.approval.emoji ?? [] as e}<div><span>{e.symbol}</span>{e.name}</div>{/each}
                </div>
                <div class="row">
                  <button class="primary" onclick={() => confirmEmoji(true)} disabled={busy}>They match</button>
                  <button onclick={() => confirmEmoji(false)} disabled={busy}>They don't match</button>
                </div>
              {:else if ai.approval?.state === 'confirmed'}
                <p>Now confirm on your other device too.</p>
              {:else}
                <p>Getting your message keys from your other device. This can take half a minute.</p>
              {/if}
              {#if ai.approval?.state === 'waiting'}
                <button class="link" onclick={() => run(() => post('/api/me/ai/approval/cancel'))} disabled={busy}>Cancel</button>
              {/if}
            </div>
          {:else}
            {#if ai.approval?.state === 'failed'}<div class="notice bad">{sentence(ai.approval.problem ?? 'That failed')}</div>{/if}
            {#if closed.length || ai.outdated || !ai.history}
              {#if !ai.encrypted}
                <p class="muted">
                  Bridged chats like WhatsApp and Signal are encrypted, and so are most private chats. To let assistants
                  read them, approve it the way you'd approve a new phone: from a device you're signed in on, or with your
                  recovery key. It counts for the keys you have now. While an assistant is connected, this server can read
                  your messages, so only do it if you trust whoever runs it.
                </p>
              {:else if closed.length}
                <p>
                  {closed.map((k) => k.name).join(', ')} can't open encrypted chats yet. Approve it to open them for all
                  your keys.
                </p>
              {/if}
              {#if ai.encrypted && !ai.history}
                <p class="muted">Opening them again starts afresh. Without a key backup, assistants lose the messages they can read now.</p>
              {/if}
              <button class="primary" onclick={() => run(() => post('/api/me/ai/approval'))} disabled={busy}>Approve from another device</button>
              <details>
                <summary>Use your recovery key instead</summary>
                <form onsubmit={openEncrypted}>
                  <label>
                    <span>Recovery key</span>
                    <input type="password" bind:value={recoveryKey} autocomplete="off" spellcheck="false" placeholder="EsT…" />
                    <small>The long code you saved when you set up Nectar or Element. It's used once and not stored.</small>
                  </label>
                  {#if !window.isSecureContext}
                    <div class="notice bad">This page isn't on https, so others on your network could see the key as you send it. Open Honeycomb over https first if you can.</div>
                  {/if}
                  <button disabled={busy || !recoveryKey.trim()}>{busy ? 'Working…' : 'Open encrypted chats'}</button>
                </form>
              </details>
            {/if}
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
  div.bad.small { color: var(--bad); }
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
  .emoji { display: flex; flex-wrap: wrap; gap: 12px; margin-bottom: 14px; }
  .emoji div { width: 72px; text-align: center; font-size: 13px; }
  .emoji span { display: block; font-size: 32px; line-height: 1.3; }
  details { margin-top: 14px; }
  summary { cursor: pointer; }
  details form { padding-top: 12px; }
  .actions { text-align: right; }
  .actions button { padding: 5px 10px; font-size: 13px; }
</style>
