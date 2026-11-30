// MusicNest service worker: caches the app shell only. Audio, covers and
// every /api/ request always go to the network.
const VERSION = '__V__';
const CACHE = 'mn-shell-' + VERSION;
const ASSET_PREFIX = '/assets/' + VERSION + '/';
const SHELL = [
  '/',
  '/manifest.webmanifest',
  ASSET_PREFIX + 'app.css',
  ASSET_PREFIX + 'icon.svg',
  ASSET_PREFIX + 'js/pages/common.js',
  ASSET_PREFIX + 'js/main.js',
  ASSET_PREFIX + 'js/api.js',
  ASSET_PREFIX + 'js/ui.js',
  ASSET_PREFIX + 'js/store.js',
  ASSET_PREFIX + 'js/router.js',
  ASSET_PREFIX + 'js/theme.js',
  ASSET_PREFIX + 'js/events.js',
  ASSET_PREFIX + 'js/lrc.js',
  ASSET_PREFIX + 'js/player.js',
  ASSET_PREFIX + 'js/playerbar.js',
  ASSET_PREFIX + 'js/download.js',
  ASSET_PREFIX + 'js/radio.js',
  ASSET_PREFIX + 'js/pages/login.js',
  ASSET_PREFIX + 'js/pages/search.js',
  ASSET_PREFIX + 'js/pages/library.js',
  ASSET_PREFIX + 'js/pages/playlists.js',
  ASSET_PREFIX + 'js/pages/downloads.js',
  ASSET_PREFIX + 'js/pages/admin.js',
];

self.addEventListener('install', (event) => {
  event.waitUntil(
    caches.open(CACHE).then((c) => c.addAll(SHELL)).then(() => self.skipWaiting())
  );
});

self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches.keys()
      .then((keys) => Promise.all(keys.filter((k) => k.startsWith('mn-shell-') && k !== CACHE).map((k) => caches.delete(k))))
      .then(() => self.clients.claim())
  );
});

self.addEventListener('fetch', (event) => {
  const req = event.request;
  if (req.method !== 'GET') return;
  const url = new URL(req.url);
  if (url.origin !== self.location.origin) return;            // CDN audio / covers
  if (url.pathname.startsWith('/api/')) return;                // never cache the API
  if (req.headers.has('range')) return;                        // media requests

  if (url.pathname.startsWith(ASSET_PREFIX)) {
    // Versioned, immutable: cache first.
    event.respondWith(caches.match(req).then((hit) => hit || fetch(req)));
    return;
  }
  if (req.mode === 'navigate') {
    // App shell: network first so a new deploy shows up, cached shell offline.
    event.respondWith(
      fetch(req).catch(() => caches.match('/', { cacheName: CACHE }))
    );
  }
});
