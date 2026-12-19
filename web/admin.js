// パスキーの管理画面（一覧・ラベル変更・削除）。確認ダイアログは使わず、削除は 2 回押しで確定する。
'use strict';

(() => {
  const $ = (id) => document.getElementById(id);
  const status = $('status');
  const tbody = $('creds').querySelector('tbody');

  function setStatus(text, cls) {
    status.textContent = text;
    status.className = 'status ' + (cls || '');
  }

  const fmt = (s) => (s ? new Date(s).toLocaleString('ja-JP') : '–');

  async function load() {
    $('reauth').hidden = true;
    try {
      const r = await Y2Auth.api('GET', '/api/credentials');
      render(r.credentials);
      setStatus(`RP ID ${r.rp_id} のパスキー ${r.credentials.length} 件`, '');
    } catch (e) {
      $('creds').hidden = true;
      if (e.code === 'reauth_required' || e.code === 'not_admin') {
        $('reauth').hidden = false;
        setStatus(e.code === 'not_admin' ? '管理者のパスキーでログインしていません' : '管理操作の前に再認証してください', 'warn');
      } else if (e.status === 401) {
        location.replace('/');
      } else {
        setStatus('取得できません: ' + Y2Auth.describeError(e), 'bad');
      }
    }
  }

  function render(creds) {
    tbody.replaceChildren();
    for (const c of creds) {
      const tr = document.createElement('tr');
      const label = document.createElement('input');
      label.value = c.label;
      label.maxLength = 64;
      label.setAttribute('aria-label', 'ラベル');
      const tdLabel = document.createElement('td');
      tdLabel.append(label);
      const kind = document.createElement('td');
      kind.textContent = (c.admin ? '管理者' : '一般') + (c.current ? '（使用中）' : '') + (c.backup_eligible ? '・同期' : '');
      const created = document.createElement('td');
      created.textContent = fmt(c.created_at);
      const used = document.createElement('td');
      used.textContent = fmt(c.last_used_at);
      const ops = document.createElement('td');
      const save = document.createElement('button');
      save.textContent = '名前を保存';
      save.type = 'button';
      save.addEventListener('click', () => rename(c.id, label.value));
      const del = document.createElement('button');
      del.textContent = '削除';
      del.type = 'button';
      del.className = 'danger';
      let armed = false;
      del.addEventListener('click', () => {
        if (!armed) {
          armed = true;
          del.textContent = 'もう一度押すと削除';
          setTimeout(() => { armed = false; del.textContent = '削除'; }, 4000);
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
      setStatus('ラベルを変更しました', 'ok');
      load();
    } catch (e) {
      handleErr(e, '変更できません');
    }
  }

  async function remove(id, current) {
    try {
      await Y2Auth.api('POST', '/api/credentials/delete', { id });
      if (current) {
        location.replace('/'); // 自分のセッションも失効した
        return;
      }
      setStatus('削除しました', 'ok');
      load();
    } catch (e) {
      handleErr(e, '削除できません');
    }
  }

  function handleErr(e, prefix) {
    if (e.code === 'reauth_required') {
      $('reauth').hidden = false;
    }
    setStatus(prefix + ': ' + Y2Auth.describeError(e), 'bad');
  }

  $('reauth-btn').addEventListener('click', async () => {
    try {
      const r = await Y2Auth.login();
      if (!r.admin) setStatus('管理者ではないパスキーでログインしました', 'warn');
      load();
    } catch (e) {
      setStatus('再認証できません: ' + Y2Auth.describeError(e), 'bad');
    }
  });

  load();
})();
