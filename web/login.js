// ログイン画面と登録画面（/enroll#token=...）。
'use strict';

(() => {
  const $ = (id) => document.getElementById(id);
  const status = $('status');
  const params = new URLSearchParams(location.hash.slice(1));
  const token = params.get('token');
  const selftest = params.has('selftest');
  // トークンをアドレスバーと履歴に残さない（メモリ上にだけ持つ）
  if (token) history.replaceState(null, '', location.pathname);

  function setStatus(text, cls) {
    status.textContent = text;
    status.className = 'status ' + (cls || '');
    if (selftest) console.log('SELFTEST login-page ' + text);
  }

  async function init() {
    if (!Y2Auth.supported()) {
      setStatus('このブラウザまたはこの URL ではパスキーを使えません（https か http://localhost で開いてください）', 'bad');
      return;
    }
    try {
      const s = await Y2Auth.api('GET', '/api/session');
      $('rp-id').textContent = s.rp_id;
      if (s.authenticated && !token) {
        location.replace('/');
        return;
      }
      if (!s.registered && !token) {
        setStatus('パスキーが未登録です。ゲートウェイのマシンで `gateway enroll --admin` を実行し、表示された URL を開いてください', 'warn');
      }
    } catch (e) {
      setStatus('状態を取得できません: ' + Y2Auth.describeError(e), 'bad');
    }
    if (token) {
      $('enroll-section').hidden = false;
      $('login-section').hidden = true;
    }
    if (selftest) runSelftest();
  }

  async function doLogin() {
    setStatus('パスキーを確認しています…');
    $('login-btn').disabled = true;
    try {
      const r = await Y2Auth.login();
      setStatus(`ログインしました（${r.label}）`, 'ok');
      if (!selftest) location.replace('/');
      return r;
    } catch (e) {
      setStatus('ログインできません: ' + Y2Auth.describeError(e), 'bad');
      throw e;
    } finally {
      $('login-btn').disabled = false;
    }
  }

  async function doEnroll() {
    setStatus('パスキーを登録しています…');
    $('enroll-btn').disabled = true;
    try {
      const r = await Y2Auth.register(token);
      setStatus(`登録しました（${r.label}${r.admin ? '、管理者' : ''}）`, 'ok');
      $('enroll-section').hidden = true;
      if (!selftest) setTimeout(() => location.replace('/'), 800);
      return r;
    } catch (e) {
      setStatus('登録できません: ' + Y2Auth.describeError(e), 'bad');
      $('enroll-btn').disabled = false;
      throw e;
    }
  }

  $('login-btn').addEventListener('click', () => { doLogin().catch(() => {}); });
  $('enroll-btn').addEventListener('click', () => { doEnroll().catch(() => {}); });

  // 自己テスト（scripts/selftest-chrome.sh。Chrome の仮想認証器で 登録 → ログアウト → ログイン → 画面へ）
  async function runSelftest() {
    if (!token) {
      // トークンなし：登録済みのパスキーでログインだけをする（設定の変更の確認で、待ち受けのポートを変えた後に、
      // 登録し直さずにログインできることを確かめる。scripts/test-settings-chrome.sh）
      try {
        const l = await doLogin();
        console.log('SELFTEST login ok admin=' + l.admin + ' reenroll=0');
        location.replace(params.has('video') ? '/#selftest-video' : '/#selftest');
      } catch (e) {
        console.log('SELFTEST auth failed ' + Y2Auth.describeError(e));
      }
      return;
    }
    try {
      const r = await doEnroll();
      console.log(`SELFTEST registered admin=${r.admin} label=${r.label}`);
      await Y2Auth.logout();
      const s = await Y2Auth.api('GET', '/api/session');
      console.log('SELFTEST logged out authenticated=' + s.authenticated);
      $('login-section').hidden = false;
      const l = await doLogin();
      console.log('SELFTEST login ok admin=' + l.admin);
      // video：入力を送らず、映像の受信だけを確かめる（scripts/selftest-helper-linux.sh。実際のデスクトップに入力しないため）
      location.replace(params.has('video') ? '/#selftest-video' : '/#selftest');
    } catch (e) {
      console.log('SELFTEST auth failed ' + Y2Auth.describeError(e));
    }
  }

  init();
})();
