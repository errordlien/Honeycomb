<script lang="ts">
  import { onMount } from 'svelte';
  import { bytes, followJob, get, post, type Invite, type Job, type MatrixUser, type UserList } from '../lib/api';
  import JobLog from '../lib/JobLog.svelte';

  let list = $state<UserList | null>(null);
  let invites = $state<Invite[]>([]);
  let error = $state('');
  let job = $state<Job | null>(null);
  let showDeactivated = $state(false);

  let username = $state('');
  let displayName = $state('');
  let password = $state('');
  let admin = $state(false);

  let inviteDays = $state(7);
  let newInvite = $state<Invite | null>(null);

  let busy = $derived(job?.state === 'running');
  let shown = $derived((list?.users ?? []).filter((u) => showDeactivated || !u.deactivated));
  let totalMedia = $derived((list?.users ?? []).reduce((n, u) => n + u.mediaBytes, 0));

  async function load() {
    try {
      list = await get<UserList>('/api/users');
      invites = list.mas ? [] : (await get<{ invites: Invite[] }>('/api/invites')).invites;
      error = '';
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function runJob(p: Promise<{ job: Job }>) {
    error = '';
    try {
      const res = await p;
      const done = await followJob(res.job.id, (j) => (job = j));
      await load();
      return done.state === 'succeeded';
    } catch (e) {
      error = (e as Error).message;
      return false;
    }
  }

  async function create(e: Event) {
    e.preventDefault();
    if (await runJob(post('/api/users', { username, displayName, password, admin }))) {
      username = displayName = password = '';
      admin = false;
    }
  }

  function change(u: MatrixUser, action: string, extra: Record<string, unknown> = {}) {
    return runJob(post(`/api/users/${encodeURIComponent(u.id)}/change`, { action, ...extra }));
  }

  function resetPassword(u: MatrixUser) {
    const pw = prompt(`New password for ${u.id} (at least 8 characters). They're signed out everywhere.`);
    if (pw) change(u, 'password', { password: pw });
  }

  function deactivate(u: MatrixUser) {
    if (confirm(`Deactivate ${u.id}? They're signed out and can't sign in. Their messages stay.`)) change(u, 'deactivate');
  }

  function reactivate(u: MatrixUser) {
    const pw = prompt(`Reactivate ${u.id} with a new password (at least 8 characters):`);
    if (pw) change(u, 'reactivate', { password: pw });
  }

  async function invite() {
    error = '';
    try {
      newInvite = await post<Invite>('/api/invites', { days: Number(inviteDays) });
      await load();
    } catch (e) {
      error = (e as Error).message;
    }
  }

  async function removeInvite(t: string) {
    try {
      await post(`/api/invites/${encodeURIComponent(t)}/delete`);
      await load();
    } catch (e) {
      error = (e as Error).message;
    }
  }

  function date(ms: number | null) {
    return ms ? new Date(ms).toLocaleDateString() : '';
  }

  onMount(load);
</script>

<h1>Users</h1>
<p class="muted">
  Everyone with an account on this server. Bridge bots and ghosts are left out.
  {#if list?.mas}Accounts live in MAS, so changes go through it.{/if}
</p>

{#if error}<div class="notice bad">{error}</div>{/if}
{#if list?.note}<div class="notice">{list.note}</div>{/if}

{#if list}
  <div class="card">
    <div class="row">
      <h2 class="grow">{shown.length} {shown.length === 1 ? 'account' : 'accounts'}</h2>
      <span class="muted">{bytes(totalMedia)} of uploads</span>
      <label class="check inline"><input type="checkbox" bind:checked={showDeactivated} /><span>Show deactivated</span></label>
    </div>
    <div class="table">
      <table>
        <thead>
          <tr><th>User</th><th>Uploads</th><th>Bridged accounts</th><th>Since</th><th></th></tr>
        </thead>
        <tbody>
          {#each shown as u (u.id)}
            <tr class={{ off: u.deactivated }}>
              <td>
                <strong>{u.displayName || u.id}</strong>
                {#if u.admin}<span class="pill warn">admin</span>{/if}
                {#if u.you}<span class="pill">you</span>{/if}
                {#if u.deactivated}<span class="pill bad">deactivated</span>{:else if u.locked}<span class="pill bad">locked</span>{/if}
                <div class="muted small">{u.id}</div>
              </td>
              <td>{bytes(u.mediaBytes)}<div class="muted small">{u.mediaCount} files</div></td>
              <td>
                {#each u.bridges as b}<div class="small">{b}</div>{:else}<span class="muted small">None</span>{/each}
              </td>
              <td class="small">{date(u.createdAt)}</td>
              <td class="actions">
                {#if u.deactivated}
                  <button onclick={() => reactivate(u)} disabled={busy}>Reactivate</button>
                {:else}
                  <button onclick={() => resetPassword(u)} disabled={busy}>Password</button>
                  <button onclick={() => change(u, 'admin', { admin: !u.admin })} disabled={busy || (u.you && u.admin)}>
                    {u.admin ? 'Remove admin' : 'Make admin'}
                  </button>
                  <button class="danger" onclick={() => deactivate(u)} disabled={busy || u.you}>Deactivate</button>
                {/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  </div>

  <div class="card">
    <h2>Create an account</h2>
    <form onsubmit={create}>
      <div class="grid">
        <label><span>Username</span><input type="text" bind:value={username} placeholder="alice" autocomplete="off" spellcheck="false" /></label>
        <label><span>Display name</span><input type="text" bind:value={displayName} placeholder="Alice" /></label>
        <label><span>Password</span><input type="password" bind:value={password} autocomplete="new-password" /></label>
      </div>
      <label class="check">
        <input type="checkbox" bind:checked={admin} />
        <span>Server admin <small>Can use Synapse's admin features in apps that have them.</small></span>
      </label>
      <button class="primary" disabled={busy || !username || password.length < 8}>Create</button>
    </form>
  </div>

  <div class="card">
    <h2>Invites</h2>
    <p class="muted">
      An invite is a one-use sign-up code. People enter it when they create their own account in Nectar or Element.
      Sign-up has to be on, with invites required, in Settings.
    </p>
    <div class="row">
      <label class="inline"><span>Valid for</span>
        <select bind:value={inviteDays}>
          <option value={1}>1 day</option><option value={7}>7 days</option><option value={30}>30 days</option><option value={0}>No expiry</option>
        </select>
      </label>
      <button onclick={invite}>Create an invite</button>
    </div>
    {#if newInvite}
      <div class="notice good">New invite: <code class="big">{newInvite.token}</code></div>
    {/if}
    {#if invites.length}
      <table>
        <thead><tr><th>Code</th><th>Uses left</th><th>Expires</th><th></th></tr></thead>
        <tbody>
          {#each invites as i (i.token)}
            <tr>
              <td><code>{i.token}</code></td>
              <td>{i.usesLeft ?? 'Unlimited'}</td>
              <td>{date(i.expiresAt) || 'Never'}</td>
              <td class="actions"><button class="danger" onclick={() => removeInvite(i.token)}>Remove</button></td>
            </tr>
          {/each}
        </tbody>
      </table>
    {:else if list.mas}
      <p class="muted small">MAS keeps its invites itself; Honeycomb can create them but not list them yet.</p>
    {/if}
  </div>

  {#if job}<JobLog {job} />{/if}
{/if}

<style>
  .small { font-size: 13px; }
  .table { overflow-x: auto; }
  table { width: 100%; border-collapse: collapse; }
  th { text-align: left; font-size: 13px; color: var(--muted); font-weight: 600; padding: 6px 8px; border-bottom: 1px solid var(--line); }
  td { padding: 10px 8px; border-bottom: 1px solid var(--line); vertical-align: top; }
  tr.off td { opacity: 0.55; }
  td .pill { margin-left: 6px; }
  .actions { text-align: right; white-space: nowrap; }
  .actions button { padding: 5px 10px; font-size: 13px; margin-left: 4px; }
  .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(200px, 1fr)); gap: 0 16px; }
  label.inline { margin: 0; }
  label.inline select { width: auto; }
  label.check.inline { align-items: center; }
  label.check.inline input { margin-top: 0; }
  .big { font-size: 18px; letter-spacing: 1px; }
</style>
