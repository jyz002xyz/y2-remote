// The computer's sound on this device (docs/ARCHITECTURE.md "Sound"). Off until switched on here, and off again when the
// page is opened anew: a browser lets a page make a sound only after a tap or a click, so it could not start by itself.
// The computer records nothing before that.
//
// The sound has an <audio> element and a media stream of its own. In the stream of the video, the browser would delay
// the video to match the sound.
(() => {
  'use strict';

  // create({ box, row, mark, note, send, msg, setText, log })
  //   box: the switch; row: shown when the computer can send its sound; mark: shown while the computer records its sound; note: why not
  //   send(on): asks the gateway (set_sound) and returns whether the message could be sent
  window.Y2Sound = { create, stereo };

  // stereo makes the browser decode both channels: Chrome does only when the fmtp of its own offer says so.
  function stereo(sdp) {
    const pt = /^a=rtpmap:(\d+) opus\/48000\/2\r?$/im.exec(sdp);
    if (!pt) return sdp;
    return sdp.replace(new RegExp(`^(a=fmtp:${pt[1]} (?!.*stereo=1)[^\\r\\n]*)`, 'm'), '$1;stereo=1');
  }

  function create(o) {
    const audio = document.createElement('audio');
    audio.setAttribute('playsinline', '');
    let offered = false; // /api/session: the gateway allows it
    let wanted = false;  // the switch
    let active = false;  // the computer sends it now
    let slow = false;    // paused: the connection is too slow
    let away = false;    // paused: the page is hidden on a phone or tablet
    // A phone or tablet that is put away stops listening. On a computer, sound goes on behind other windows
    // (asked each time: a tablet can get a keyboard with a trackpad, and lose it again)
    const mobile = window.matchMedia('(hover: none) and (pointer: coarse)');

    // On an iPhone, sound of the type "playback" is heard also with the ring switch off, and stops other apps' sound
    function session(type) {
      try { if (navigator.audioSession) navigator.audioSession.type = type; } catch { /* not supported */ }
    }

    function play() {
      if (!audio.srcObject) return;
      audio.play().then(() => o.log('playing'), (e) => {
        if (e && e.name === 'AbortError') return;
        o.log('refused ' + (e && e.name));
        set(false);
        o.setText(o.note, o.msg('The browser did not allow the sound. Switch it on again'));
      });
    }

    function show() {
      o.box.checked = wanted;
      // Also while it is paused: the computer goes on recording, and the sound comes back by itself
      o.mark.hidden = !(wanted && active);
      o.setText(o.mark, slow ? o.msg('Sound paused') : o.msg('Sound on'));
      if (!wanted) return;
      if (slow) o.setText(o.note, o.msg('Paused: the connection is too slow for the sound'));
      else o.setText(o.note, '');
    }

    function set(on) {
      wanted = on;
      if (on) {
        session('playback');
        play();
      } else {
        active = slow = false;
        audio.pause();
        session('auto');
        o.setText(o.note, '');
      }
      o.send(on);
      show();
    }

    o.box.addEventListener('change', () => set(o.box.checked));
    // putAway stops the sound when a phone or tablet is hidden, and starts it when the page is seen again. What the device
    // is matters only for stopping: the page may be seen again with a keyboard that was attached meanwhile
    function putAway() {
      const now = document.visibilityState === 'hidden' && (away || mobile.matches);
      if (now === away) return;
      away = now;
      if (!wanted) return;
      if (away) audio.pause();
      else play();
      o.send(!away);
    }
    document.addEventListener('visibilitychange', putAway);
    // The keyboard is taken off while the page is hidden
    if (mobile.addEventListener) mobile.addEventListener('change', putAway);

    return {
      // allow: what /api/session says; before the connection is made
      allow(yes) { offered = yes; },
      // offer adds the audio line to the connection (nothing arrives on it until the switch is on)
      offer(pc) { if (offered) pc.addTransceiver('audio', { direction: 'recvonly' }); },
      track(t) {
        audio.srcObject = new MediaStream([t]);
        if (wanted && !away) play();
      },
      // opened: a new connection starts without sound
      opened() {
        active = slow = false;
        if (wanted && !away) o.send(true);
        show();
      },
      // closed: nothing arrives without a connection. The switch stays for the next one
      closed() { active = slow = false; show(); },
      available(yes) {
        o.row.hidden = !(yes && offered);
        if (!yes) { active = false; show(); }
      },
      state(on) {
        const failed = wanted && !on && !away;
        active = on;
        show();
        if (failed) o.setText(o.note, o.msg('The computer cannot send its sound now'));
      },
      slow(yes) { slow = yes; show(); },
      stop() { if (wanted) set(false); },
      wanted: () => wanted,
      element: audio,
    };
  }
})();
