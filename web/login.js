// Login page and enrollment page (/enroll#token=...).
'use strict';

(() => {
  const I = window.Y2I18n;
  const { t, msg } = I;
  const $ = (id) => document.getElementById(id);
  const status = $('status');
  const params = new URLSearchParams(location.hash.slice(1));
  const token = params.get('token');
  // Self-test only when the gateway runs with -dev-selftest (init turns it off otherwise)
  let selftest = params.has('selftest');
  // Keep the token out of the address bar and the history (hold it in memory only)
  if (token) history.replaceState(null, '', location.pathname);
  // Where to go after the login: the practice page was asked for, or its login had ended
  let practice = location.pathname === '/practice';
  const inside = () => (practice ? '/practice' : '/');

  I.apply();
  // "Register a passkey (standard)." is one sentence with the kind in a <span id="enroll-kind">: translate the
  // whole sentence and put the span where {kind} is, so the word order can differ between languages
  {
    const p = $('enroll-text');
    const kind = $('enroll-kind');
    kind.textContent = t('standard');
    const [before, after] = t('Register a passkey ({kind}).').split('{kind}');
    p.replaceChildren(before, kind, after || '');
  }

  // m is a message (Y2I18n.msg) or a plain string. The page shows it translated; the selftest log is English
  function setStatus(m, cls) {
    status.textContent = I.text(m);
    status.className = 'status ' + (cls || '');
    if (selftest) console.log('SELFTEST login-page ' + I.text(m, true));
  }

  async function init() {
    if (!Y2Auth.supported()) {
      setStatus(msg('Passkeys cannot be used in this browser or at this URL (open it over https or at http://localhost)'), 'bad');
      return;
    }
    try {
      const s = await Y2Auth.api('GET', '/api/session');
      if (!s.selftest) selftest = false;
      $('rp-id').textContent = s.rp_id;
      if (s.authenticated && !token) {
        location.replace(inside());
        return;
      }
      if (!s.registered && !token) {
        setStatus(msg('No passkey is registered yet. Run `y2-remote-gateway enroll --admin` on the gateway machine and open the URL it prints'), 'warn');
      }
    } catch (e) {
      selftest = false;
      setStatus(msg('Cannot get the status: {error}', { error: Y2Auth.describeError(e) }), 'bad');
    }
    if (token) {
      $('enroll-section').hidden = false;
      $('login-section').hidden = true;
    }
    if (selftest) runSelftest();
  }

  async function doLogin() {
    setStatus(msg('Checking the passkey…'));
    $('login-btn').disabled = $('practice-btn').disabled = true;
    try {
      const r = await Y2Auth.login();
      setStatus(msg('Logged in ({label})', { label: r.label }), 'ok');
      if (!selftest) location.replace(inside());
      return r;
    } catch (e) {
      setStatus(msg('Cannot log in: {error}', { error: Y2Auth.describeError(e) }), 'bad');
      throw e;
    } finally {
      $('login-btn').disabled = $('practice-btn').disabled = false;
    }
  }

  async function doEnroll() {
    setStatus(msg('Registering the passkey…'));
    $('enroll-btn').disabled = true;
    try {
      const r = await Y2Auth.register(token);
      setStatus(r.admin ? msg('Registered ({label}, admin)', { label: r.label }) : msg('Registered ({label})', { label: r.label }), 'ok');
      $('enroll-section').hidden = true;
      if (!selftest) setTimeout(() => location.replace('/'), 800);
      return r;
    } catch (e) {
      setStatus(msg('Cannot register: {error}', { error: Y2Auth.describeError(e) }), 'bad');
      $('enroll-btn').disabled = false;
      throw e;
    }
  }

  $('login-btn').addEventListener('click', () => { practice = false; doLogin().catch(() => {}); });
  $('practice-btn').addEventListener('click', () => { practice = true; doLogin().catch(() => {}); });
  $('enroll-btn').addEventListener('click', () => { doEnroll().catch(() => {}); });

  // Self-test (scripts/selftest-chrome.sh; Chrome's virtual authenticator: register -> log out -> log in -> main page)
  async function runSelftest() {
    if (!token) {
      // No token: only log in with the registered passkey (the settings-change check uses this to confirm that, after
      // the listening port changed, logging in works without registering again; scripts/test-settings-chrome.sh)
      try {
        const l = await doLogin();
        console.log('SELFTEST login ok admin=' + l.admin + ' reenroll=0');
        location.replace(params.has('video') ? '/#selftest-video' : '/#selftest');
      } catch (e) {
        console.log('SELFTEST auth failed ' + I.text(Y2Auth.describeError(e), true));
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
      // video: send no input and only check that video is received (scripts/selftest-helper-linux.sh; so that nothing
      // is typed into the real desktop)
      location.replace(params.has('video') ? '/#selftest-video' : '/#selftest');
    } catch (e) {
      console.log('SELFTEST auth failed ' + I.text(Y2Auth.describeError(e), true));
    }
  }

  init();
})();
