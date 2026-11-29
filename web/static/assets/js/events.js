// Server-sent events (/api/events). Falls back quietly when the endpoint is
// not deployed: EventSource closes on a non-200 response, and we retry later.

import { emit } from './store.js';

let es = null;
let retryTimer = null;
let status = 'off'; // off | connecting | live | unavailable

export function eventsStatus() { return status; }

function setStatus(s) {
  status = s;
  emit('events:status', s);
}

export function startEvents() {
  stopEvents();
  setStatus('connecting');
  es = new EventSource('/api/events', { withCredentials: true });
  es.addEventListener('open', () => setStatus('live'));
  for (const name of ['job', 'library', 'playlist']) {
    es.addEventListener(name, (ev) => {
      let data;
      try { data = JSON.parse(ev.data); } catch { return; }
      emit('sse:' + name, data);
    });
  }
  es.addEventListener('error', () => {
    if (es && es.readyState === EventSource.CLOSED) {
      // 404 (not deployed yet), 401, or server gone: retry in 30s.
      setStatus('unavailable');
      es.close();
      es = null;
      clearTimeout(retryTimer);
      retryTimer = setTimeout(startEvents, 30000);
    } else {
      setStatus('connecting'); // browser auto-reconnects with Last-Event-ID
    }
  });
}

export function stopEvents() {
  clearTimeout(retryTimer);
  if (es) { es.close(); es = null; }
  setStatus('off');
}
