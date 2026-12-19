// Passkey management page (list, rename, delete). No confirmation dialog: deleting needs a second press.
'use strict';

(() => {
  const I = window.Y2I18n;
  const { t, msg } = I;
  const $ = (id) => document.getElementById(id);
  const status = $('status');
  const tbody = $('creds').querySelector('tbody');

  I.apply();

  // m is a message (Y2I18n.msg) or a plain string
  function setStatus(m, cls) {
    I.setText(status, m);
    status.className = 'status ' + (cls || '');
  }

  const fmt = (s) => (s ? new Date(s).toLocaleString(I.lang() === 'ja' ? 'ja-JP' : 'en-US') : '–');

  async function load() {
    $('reauth').hidden = true;
    try {
      const r = await Y2Auth.api('GET', '/api/credentials');
      render(r.credentials);
      setStatus(msg('{count} passkeys for RP ID {rpid}', { count: r.credentials.length, rpid: r.rp_id }), '');
    } catch (e) {
      $('creds').hidden = true;
      if (e.code === 'reauth_required' || e.code === 'not_admin') {
        $('reauth').hidden = false;
        setStatus(e.code === 'not_admin' ? msg('You are not logged in with an admin passkey') : msg('Authenticate again before managing passkeys'), 'warn');
      } else if (e.status === 401) {
        location.replace('/');
      } else {
        setStatus(msg('Cannot load the list: {error}', { error: Y2Auth.describeError(e) }), 'bad');
      }
    }
  }

  function kindText(c) {
    let s = c.admin ? t('Admin') : t('Standard');
    if (c.current) s = t('{kind} (current)', { kind: s });
    if (c.backup_eligible) s = t('{kind}, synced', { kind: s });
    return s;
  }

  function render(creds) {
    tbody.replaceChildren();
    for (const c of creds) {
      const tr = document.createElement('tr');
      const label = document.createElement('input');
      label.value = c.label;
      label.maxLength = 64;
      label.setAttribute('aria-label', t('Label'));
      const tdLabel = document.createElement('td');
      tdLabel.append(label);
      const kind = document.createElement('td');
      kind.textContent = kindText(c);
      const created = document.createElement('td');
      created.textContent = fmt(c.created_at);
      const used = document.createElement('td');
      used.textContent = fmt(c.last_used_at);
      const ops = document.createElement('td');
      const save = document.createElement('button');
      save.textContent = t('Save name');
      save.type = 'button';
      save.addEventListener('click', () => rename(c.id, label.value));
      const del = document.createElement('button');
      del.textContent = t('Delete');
      del.type = 'button';
      del.className = 'danger';
      let armed = false;
      del.addEventListener('click', () => {
        if (!armed) {
          armed = true;
          del.textContent = t('Press again to delete');
          setTimeout(() => { armed = false; del.textContent = t('Delete'); }, 4000);
          return;
        }
        remove(c.id, c.current);
      });
      ops.append(save, del);
      tr.append(tdLabel, kind, created, used, ops);
      tbody.append(tr);
    }
    $('creds').hidden = false;
  }

  async function rename(id, label) {
    try {
      await Y2Auth.api('POST', '/api/credentials/rename', { id, label });
      setStatus(msg('Label changed'), 'ok');
      load();
    } catch (e) {
      handleErr(e, msg('Cannot change the label: {error}', { error: Y2Auth.describeError(e) }));
    }
  }

  async function remove(id, current) {
    try {
      await Y2Auth.api('POST', '/api/credentials/delete', { id });
      if (current) {
        location.replace('/'); // our own session was revoked too
        return;
      }
      setStatus(msg('Deleted'), 'ok');
      load();
    } catch (e) {
      handleErr(e, msg('Cannot delete: {error}', { error: Y2Auth.describeError(e) }));
    }
  }

  function handleErr(e, m) {
    if (e.code === 'reauth_required') {
      $('reauth').hidden = false;
    }
    setStatus(m, 'bad');
  }

  $('reauth-btn').addEventListener('click', async () => {
    try {
      const r = await Y2Auth.login();
      if (!r.admin) setStatus(msg('Logged in with a passkey that is not an admin passkey'), 'warn');
      load();
    } catch (e) {
      setStatus(msg('Cannot authenticate again: {error}', { error: Y2Auth.describeError(e) }), 'bad');
    }
  });

  load();
})();
