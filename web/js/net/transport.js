// Browser-only WebRTC Direct transport (contract 2.5). Nothing here touches
// browser globals at import time, so the module still imports in Node.
// This is the only module of the logic layer that uses browser APIs.

import { buildAnswer } from './sdp.js';
import { nullLog } from '../util/log.js';

// Remote-code mode: public WebTorrent trackers relay the SDP offer/answer,
// then WebRTC connects phone and PC directly (full ICE with STUN).
const REMOTE_TRACKERS = ['wss://tracker.openwebtorrent.com', 'wss://tracker.webtorrent.dev'];
const REMOTE_STUN = [{ urls: ['stun:stun.l.google.com:19302', 'stun:stun.cloudflare.com:3478'] }];

function latin1(bytes) {
  let s = '';
  for (const b of bytes) s += String.fromCharCode(b);
  return s;
}

function randomId(prefix) {
  const b = new Uint8Array(20);
  globalThis.crypto.getRandomValues(b);
  const p = new TextEncoder().encode(prefix);
  b.set(p.slice(0, 20));
  return latin1(b);
}

async function remoteInfoHash(code) {
  const digest = await globalThis.crypto.subtle.digest('SHA-1', new TextEncoder().encode('iwyknet/remote/' + code));
  return latin1(new Uint8Array(digest));
}

function gatherComplete(pc, ms = 6000) {
  if (pc.iceGatheringState === 'complete') return Promise.resolve();
  return new Promise((resolve) => {
    const t = setTimeout(done, ms);
    function done() {
      clearTimeout(t);
      pc.onicegatheringstatechange = null;
      resolve();
    }
    pc.onicegatheringstatechange = () => {
      if (pc.iceGatheringState === 'complete') done();
    };
  });
}

// Announces an offer on every tracker in parallel; resolves with the first
// answer for offerId, rejects when every tracker failed or timeout hits.
function announceOffer(trackers, infoHash, peerId, offerId, sdp, { log, timeoutMs = 20000, isCancelled }) {
  return new Promise((resolve, reject) => {
    let pending = trackers.length;
    let settled = false;
    const sockets = [];
    const timer = setTimeout(() => fail(new Error('no answer from the game (code unknown or network blocked)')), timeoutMs);
    function cleanup() {
      clearTimeout(timer);
      for (const ws of sockets) {
        try { ws.close(); } catch { /* ignore */ }
      }
    }
    function done(answerSdp) {
      if (settled) return;
      settled = true;
      cleanup();
      resolve(answerSdp);
    }
    function fail(err) {
      if (settled) return;
      settled = true;
      cleanup();
      reject(err);
    }
    function oneFailed() {
      if (--pending === 0) fail(new Error('signaling unreachable (check the internet connection)'));
    }
    for (const url of trackers) {
      let ws;
      try {
        ws = new WebSocket(url);
      } catch {
        oneFailed();
        continue;
      }
      sockets.push(ws);
      ws.onopen = () => {
        try {
          ws.send(JSON.stringify({
            action: 'announce', info_hash: infoHash, peer_id: peerId,
            uploaded: 0, downloaded: 0, left: 1, event: 'started', numwant: 5,
            offers: [{ offer_id: offerId, offer: { type: 'offer', sdp } }],
          }));
        } catch (e) {
          log.warn('tracker ' + url + ': ' + e.message);
          try { ws.close(); } catch { /* ignore */ }
          oneFailed();
        }
      };
      ws.onerror = () => {};
      ws.onclose = () => oneFailed();
      ws.onmessage = (ev) => {
        if (settled || (isCancelled && isCancelled())) return;
        let m;
        try { m = JSON.parse(ev.data); } catch { return; }
        if (m['failure reason']) {
          log.warn('tracker ' + url + ': ' + m['failure reason']);
          return;
        }
        if (m.action === 'announce' && m.answer && m.answer.sdp && m.offer_id === offerId) {
          done(m.answer.sdp);
        }
      };
    }
    if (trackers.length === 0) fail(new Error('no signaling configured'));
  });
}

export function createRtcTransport(params, { log = nullLog } = {}) {
  let pc = null;
  let dc = null;
  let opened = false;
  let closed = false;
  let rejectOpen = null;

  const t = {
    onText: null,
    onBinary: null,
    onClose: null,
    get bufferedAmount() {
      try {
        return dc ? dc.bufferedAmount : 0;
      } catch {
        return 0;
      }
    },
    open,
    sendText,
    sendBinary,
    close,
  };

  function lost(why) {
    if (closed) return;
    if (!opened) {
      if (rejectOpen) rejectOpen(new Error(why));
      return;
    }
    closed = true;
    log.info('transport lost: ' + why);
    shutdown();
    if (t.onClose) t.onClose(why);
  }

  function shutdown() {
    try {
      if (dc) dc.close();
    } catch {
      // ignore
    }
    try {
      if (pc) pc.close();
    } catch {
      // ignore
    }
  }

  async function open() {
    const RTC = globalThis.RTCPeerConnection;
    if (typeof RTC !== 'function') throw new Error('WebRTC is not available');
    const remote = typeof params.r === 'string' && params.r.length > 0;
    pc = new RTC({ iceServers: remote ? REMOTE_STUN : [] });
    dc = pc.createDataChannel('game', { negotiated: true, id: 0 });
    dc.binaryType = 'arraybuffer';
    const openPromise = new Promise((resolve, reject) => {
      rejectOpen = reject;
      dc.onopen = () => {
        if (closed) return;
        opened = true;
        rejectOpen = null;
        resolve();
      };
    });
    // close() may reject it while the offer is still being made, before it is awaited below
    openPromise.catch(() => {});
    dc.onclose = () => lost('channel closed');
    dc.onerror = (e) => log.warn('channel error: ' + ((e && e.error && e.error.message) || 'unknown'));
    dc.onmessage = (e) => {
      if (closed) return;
      const d = e.data;
      if (typeof d === 'string') {
        if (t.onText) t.onText(d);
      } else if (d instanceof ArrayBuffer) {
        if (t.onBinary) t.onBinary(new Uint8Array(d));
      } else if (ArrayBuffer.isView(d)) {
        if (t.onBinary) t.onBinary(new Uint8Array(d.buffer, d.byteOffset, d.byteLength));
      } else {
        log.warn('unexpected data channel payload');
      }
    };
    pc.onconnectionstatechange = () => {
      const s = pc.connectionState;
      log.debug('pc ' + s);
      if (s === 'failed' || s === 'closed') lost('connection ' + s);
    };
    pc.oniceconnectionstatechange = () => log.debug('ice ' + pc.iceConnectionState);
    const offer = await pc.createOffer();
    await pc.setLocalDescription(offer);
    let answerSdp;
    if (remote) {
      await gatherComplete(pc);
      const infoHash = await remoteInfoHash(params.r);
      const peerId = randomId('-IWYK-P-');
      const offerId = randomId('-IWYK-O-');
      if (closed) throw new Error('closed');
      log.info('remote code ' + params.r + ': offer announced on ' + REMOTE_TRACKERS.length + ' tracker(s)');
      answerSdp = await announceOffer(REMOTE_TRACKERS, infoHash, peerId, offerId, pc.localDescription.sdp, {
        log, isCancelled: () => closed,
      });
      if (closed) throw new Error('closed');
    } else {
      answerSdp = buildAnswer(params, offer.sdp);
    }
    await pc.setRemoteDescription({ type: 'answer', sdp: answerSdp });
    await openPromise;
  }

  function sendText(s) {
    if (closed || !dc || dc.readyState !== 'open') return false;
    try {
      dc.send(s);
      return true;
    } catch (e) {
      log.warn('send failed: ' + e.message);
      return false;
    }
  }

  function sendBinary(bytes) {
    if (closed || !dc || dc.readyState !== 'open') return false;
    try {
      dc.send(bytes);
      return true;
    } catch (e) {
      log.warn('send failed: ' + e.message);
      return false;
    }
  }

  function close() {
    if (closed) return;
    closed = true;
    if (rejectOpen) rejectOpen(new Error('closed'));
    shutdown();
  }

  return t;
}

// Calls fn('visible' | 'pageshow') when the page comes back to the
// foreground. Returns an unsubscribe function. No-op outside a browser.
export function watchVisibility(fn) {
  const doc = globalThis.document;
  const win = globalThis.window;
  if (!doc || typeof doc.addEventListener !== 'function') return () => {};
  const onVis = () => {
    if (doc.visibilityState === 'visible') fn('visible');
  };
  const onShow = () => fn('pageshow');
  doc.addEventListener('visibilitychange', onVis);
  if (win && typeof win.addEventListener === 'function') win.addEventListener('pageshow', onShow);
  return () => {
    doc.removeEventListener('visibilitychange', onVis);
    if (win && typeof win.removeEventListener === 'function') win.removeEventListener('pageshow', onShow);
  };
}

// What device.js needs to know about this browser, read at call time.
export function browserEnvironment() {
  const nav = globalThis.navigator || {};
  const scr = globalThis.screen || {};
  return {
    ua: String(nav.userAgent || ''),
    maxTouchPoints: Number(nav.maxTouchPoints) || 0,
    screenWidth: Number(scr.width) || 0,
    screenHeight: Number(scr.height) || 0,
    language: String(nav.language || 'en-US'),
  };
}
