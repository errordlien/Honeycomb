<script lang="ts">
  import { onDestroy, onMount } from 'svelte';
  import QRCode from 'qrcode';
  import {
    cancelLogin, fillCookieFields, loginState, logout, msg, parsePasted, startLogin, submitStep, waitStep, whoami,
    type L10n, type LoginStep, type Whoami,
  } from './login';

  let { bridge, hint = '', onchange }: { bridge: string; hint?: string; onchange?: () => void } = $props();

  let info = $state<Whoami | null>(null);
  let step = $state<LoginStep | null>(null);
  let values = $state<Record<string, string>>({});
  let pasted = $state('');
  let qr = $state('');
  let error = $state('');
  let working = $state(false);
  let done = $state('');
  let waiter: AbortController | null = null;

  async function load() {
    try {
      info = await whoami(bridge);
      error = '';
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function show(next: LoginStep) {
    step = next;
    values = {};
    pasted = '';
    qr = '';
    if (next.type === 'complete') {
      step = null;
      done = 'Logged in. Your chats will appear in Nectar shortly.';
      await load();
      onchange?.();
      return;
    }
    if (next.type === 'user_input') {
      for (const f of next.user_input?.fields ?? []) values[f.id] = f.default_value ?? '';
    }
    if (next.type === 'display_and_wait') {
      const d = next.display_and_wait;
      if (d?.type === 'qr' && d.data) {
        qr = await QRCode.toDataURL(d.data, { margin: 2, width: 280, errorCorrectionLevel: 'L' });
      }
      wait(next);
    }
  }

  // display_and_wait is a long poll: it answers when you scan the code (or
  // with a fresh code when the old one expires).
  async function wait(s: LoginStep) {
    waiter?.abort();
    const ctl = new AbortController();
    waiter = ctl;
    try {
      const next = await waitStep(bridge, s, ctl.signal);
      if (!ctl.signal.aborted) await show(next);
    } catch (e) {
      if (ctl.signal.aborted) return;
      fail(e);
    }
  }

  function fail(e: unknown) {
    error = (e as Error).message;
    step = null;
    qr = '';
  }

  async function begin(flow: string) {
    error = done = '';
    working = true;
    try {
      await show(await startLogin(bridge, flow));
    } catch (e) {
      fail(e);
    } finally {
      working = false;
    }
  }

  async function submit() {
    if (!step) return;
    working = true;
    error = '';
    try {
      const body: Record<string, string> = {};
      for (const [k, v] of Object.entries(values)) if (v !== '') body[k] = v.trim();
      await show(await submitStep(bridge, step, body));
    } catch (e) {
      error = (e as Error).message; // keep the form so it can be fixed
    } finally {
      working = false;
    }
  }

  async function cancel() {
    waiter?.abort();
    const s = step;
    step = null;
    qr = '';
    if (s) await cancelLogin(bridge, s.login_id).catch(() => {});
  }

  async function signOut(id: string, name: string) {
    if (!confirm(`Log ${name || id} out of this bridge? Its chats stop syncing.`)) return;
    try {
      await logout(bridge, id);
    } catch (e) {
      error = (e as Error).message;
    }
    await load();
    onchange?.();
  }

  function applyPaste() {
    if (!step?.cookies) return;
    const found = fillCookieFields(step.cookies.fields, parsePasted(pasted));
    values = { ...values, ...found };
  }

  function sourceLabel(s: { type: string; name: string; cookie_domain?: string }) {
    switch (s.type) {
      case 'cookie': return `cookie ${s.name}${s.cookie_domain ? ' (' + s.cookie_domain + ')' : ''}`;
      case 'request_header': return `request header ${s.name}`;
      case 'local_storage': return `local storage ${s.name}`;
      default: return `${s.type.replaceAll('_', ' ')} ${s.name}`;
    }
  }

  let cookiesMissing = $derived(
    step?.type === 'cookies' && (step.cookies?.fields ?? []).some((f) => f.required && !values[f.id]),
  );
  let disp = $derived(step?.display_and_wait);
  let ck = $derived(step?.cookies);
  const optValue = (o: string | { value: string }) => (typeof o === 'string' ? o : o.value);
  const optLabel = (o: string | { value: string; label: L10n }) => (typeof o === 'string' ? o : msg(o.label) || o.value);
  let unsupported = $derived(step && (step.type === 'client_http' || step.type === 'webauthn'));

  onMount(load);
  onDestroy(() => waiter?.abort());
</script>

<div class="login">
  {#if error}<div class="notice bad">{error}</div>{/if}
  {#if done}<div class="notice good">{done}</div>{/if}

  {#if info}
    <h3>Accounts</h3>
    {#if !info.logins?.length}
      <p class="muted">Not logged in yet. {hint}</p>
    {/if}
    {#each info.logins ?? [] as l (l.id)}
      <div class="acct">
        <div class="grow">
          <strong>{l.profile?.name || l.name || l.id}</strong>
          <div class="muted small">
            {[l.profile?.phone, l.profile?.username, l.profile?.email].filter(Boolean).join(' · ') || l.id}
            {#if loginState(l).reason} · {loginState(l).reason}{/if}
          </div>
        </div>
        <span class={['pill', loginState(l).tone]}>{loginState(l).label}</span>
        {#if loginState(l).tone === 'bad'}
          {#each info.login_flows.slice(0, 1) as f}
            <button onclick={() => begin(f.id)} disabled={working || !!step}>Log in again</button>
          {/each}
        {/if}
        <button onclick={() => signOut(l.id, l.profile?.name || l.name)} disabled={working}>Log out</button>
      </div>
    {/each}

    {#if !step}
      <h3>Add an account</h3>
      <div class="flows">
        {#each info.login_flows.filter((f) => !f.relogin_only) as f (f.id)}
          <button class="flow" onclick={() => begin(f.id)} disabled={working}>
            <strong>{msg(f.name)}</strong>
            <span class="muted small">{msg(f.description)}</span>
          </button>
        {/each}
      </div>
    {/if}
  {:else if !error}
    <p class="muted">Asking the bridge…</p>
  {/if}

  {#if step}
    <div class="step card">
      {#if step.instructions}<p>{msg(step.instructions)}</p>{/if}

      {#if unsupported}
        <p class="error">This login needs a step Honeycomb can't do in the browser yet ({step.type}). Try another login method.</p>
      {:else if step.type === 'display_and_wait'}
        {#if disp?.type === 'qr' && qr}
          <img class="qr" src={qr} alt="QR code to scan with your phone" width="280" height="280" />
        {:else if disp?.type === 'code'}
          <div class="code">{disp?.data}</div>
        {:else if disp?.type === 'emoji'}
          <div class="code emoji">{disp?.data}</div>
        {/if}
        <p class="muted small">Waiting for your phone…</p>
      {:else if step.type === 'user_input'}
        <form onsubmit={(e) => { e.preventDefault(); submit(); }}>
          {#each step.user_input?.fields ?? [] as f (f.id)}
            <label>
              <span>{msg(f.name)}{f.optional ? ' (optional)' : ''}</span>
              {#if f.type === 'select' && f.options}
                <select bind:value={values[f.id]}>
                  {#each f.options as o}
                    <option value={optValue(o)}>{optLabel(o)}</option>
                  {/each}
                </select>
              {:else}
                <input
                  type={f.type === 'password' ? 'password' : 'text'}
                  bind:value={values[f.id]}
                  placeholder={msg(f.placeholder) || (f.type === 'phone_number' ? '+61 4xx xxx xxx' : '')}
                  autocomplete={f.type === 'password' ? 'current-password' : f.type === '2fa_code' ? 'one-time-code' : 'off'}
                  required={!f.optional}
                />
              {/if}
              {#if f.description}<small>{msg(f.description)}</small>{/if}
            </label>
          {/each}
          <button class="primary" type="submit" disabled={working}>Continue</button>
        </form>
      {:else if step.type === 'cookies'}
        <ol class="small">
          <li>Open <a href={ck?.url} target="_blank" rel="noopener noreferrer">{ck?.url}</a> in a private window and sign in.</li>
          <li>Open the developer tools (F12), go to the Network tab, reload, right-click any request to that site and choose <em>Copy as cURL (bash)</em>.</li>
          <li>Paste it below. Honeycomb picks out what the bridge needs; nothing else is sent. Then close the window without logging out.</li>
        </ol>
        <textarea class="code paste" bind:value={pasted} oninput={applyPaste} placeholder="curl 'https://…' -H 'cookie: …'" spellcheck="false"></textarea>
        <details open={!!pasted && cookiesMissing}>
          <summary class="small">Or fill the values in by hand</summary>
          {#each ck?.fields ?? [] as f (f.id)}
            <label>
              <span>{f.id}{f.required ? '' : ' (optional)'}</span>
              <input type="text" bind:value={values[f.id]} spellcheck="false" />
              <small>From {f.sources.map(sourceLabel).join(' or ')}</small>
            </label>
          {/each}
        </details>
        {#if pasted && cookiesMissing}
          <p class="warnline small">Some required values weren't in what you pasted. Make sure you're signed in, and copy a request to the site itself.</p>
        {/if}
        <button class="primary" onclick={submit} disabled={working || cookiesMissing}>Log in</button>
      {/if}
      <div class="row end">
        <button onclick={cancel}>Cancel</button>
      </div>
    </div>
  {/if}
</div>

<style>
  .login { padding: 8px 0 14px; }
  h3 { font-size: 1rem; margin: 12px 0 6px; }
  .acct { display: flex; gap: 10px; align-items: center; padding: 8px 0; flex-wrap: wrap; }
  .flows { display: grid; grid-template-columns: repeat(auto-fill, minmax(220px, 1fr)); gap: 8px; }
  .flow { text-align: left; display: grid; gap: 2px; }
  .step { background: var(--ink); margin-top: 12px; }
  .qr { display: block; background: #fff; border-radius: 10px; margin: 8px 0; }
  .code { font-family: 'JetBrains Mono', ui-monospace, Menlo, monospace; font-size: 2rem; letter-spacing: 0.15em; padding: 10px 0; }
  .emoji { letter-spacing: 0.3em; }
  .paste { width: 100%; height: 110px; margin: 6px 0 10px; }
  .small { font-size: 13px; }
  .warnline { color: var(--warn); }
  .end { justify-content: flex-end; margin-top: 10px; }
  ol { padding-left: 20px; }
  details { margin-bottom: 10px; }
</style>
