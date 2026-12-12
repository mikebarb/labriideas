// public/sw.js
//
// Offline app shell for the L'Abri Ideas Library.
//
// ─── Organisation ───
//
//   1. CONFIG      everything that changes as the app grows
//   2. Cache keys  derived from CONFIG, never hand-maintained
//   3. Strategies  generic, one job each
//   4. Lifecycle   install (precache), activate (cleanup)
//   5. Router      a short table: which strategy serves what
//
// Adding a route, an exclusion, or a cached asset class should be a CONFIG
// edit. If a change instead requires touching the router, that is a signal the
// new case deserves its own named strategy rather than another `if`.
//
// ─── Deliberately NOT cached here ───
//
//   /api/*            live data — catalogue, abstracts, signed URLs
//   *.mp3, *.m4a …    OPFS owns offline audio
//   cross-origin      R2 signed URLs; OPFS owns offline slims. Their query
//                     strings carry a rotating signature, so caching by URL
//                     here would add an entry on every fetch and grow without
//                     bound.
//
// ─── Maintenance rule ───
//
// Bump CACHE_VERSION when a caching RULE changes — not on content deploys.
// Navigations are network-first and /_astro assets are content-hashed, so
// ordinary content updates never need a bump. Activate deletes every cache
// whose name differs from CACHE_NAME.

const CACHE_VERSION = 'v2';
const CACHE_NAME = `labri-app-shell-${CACHE_VERSION}`;

const CONFIG = {
  /** Document served when a navigation fails and nothing else is cached. */
  fallback: '/offline.html',

  /**
   * Routes whose HTML is byte-identical for every query string.
   *
   * Astro emits static HTML, so /transcript?file=A and /transcript?file=B are
   * the same document; only the runtime reads the query. Keying the cache by
   * full URL stored one entry per lecture and missed on every other lecture
   * offline — the defect this list exists to avoid.
   */
  shellRoutes: ['/transcript'],

  /** Pathname patterns never intercepted; the browser handles them directly. */
  ignore: [
    /\/api\//,                // live API
    /\.(mp3|m4a|wav|ogg)$/i,  // OPFS audio cache
  ],

  /** Same-origin asset classes with a non-default strategy. */
  assetRules: [
    // Vite content-hashes these, so a given URL can never change content.
    { test: /^\/_astro\//, strategy: 'cacheFirst' },
  ],

  /** Strategy for any other same-origin GET. */
  defaultAssetStrategy: 'staleWhileRevalidate',
};

// ─── Cache keys ───

/**
 * Canonical key for a shell route: absolute, forced trailing slash, no query,
 * no hash. Collapsing /transcript and /transcript/ prevents a redirect to the
 * trailing-slash form from creating a duplicate entry.
 */
function shellKey(pathname) {
  const p = pathname.endsWith('/') ? pathname : `${pathname}/`;
  return new URL(p, self.location.origin).toString();
}

const SHELL_KEYS = new Set(CONFIG.shellRoutes.map(shellKey));

// ─── Strategies ───
//
// Uniform signature (event, request, cacheKey). None of these call
// respondWith(); the router owns that decision. `event` is part of every
// signature because staleWhileRevalidate must extend the worker's lifetime
// with waitUntil() to keep the background refresh alive after the response has
// been handed to the page.

/** Cache first, then network. Correct only for immutable (hashed) URLs. */
async function cacheFirst(event, request, cacheKey) {
  const cache = await caches.open(CACHE_NAME);
  const hit = await cache.match(cacheKey);
  return hit ?? fetchAndCache(request, cacheKey, cache);
}

/**
 * Serve cached immediately, refresh from network in the background.
 * Correct for stable URLs whose content may legitimately change.
 */
async function staleWhileRevalidate(event, request, cacheKey) {
  const cache = await caches.open(CACHE_NAME);
  const hit = await cache.match(cacheKey);

  const refresh = fetchAndCache(request, cacheKey, cache).catch(() => undefined);
  event.waitUntil(refresh);

  return hit ?? (await refresh) ?? Response.error();
}

const STRATEGIES = { cacheFirst, staleWhileRevalidate };

/**
 * Fetch and store. Only successful same-origin responses are cached: a stored
 * opaque or error response would later be served to the page as its content.
 */
async function fetchAndCache(request, cacheKey, cache) {
  const response = await fetch(request);
  if (response.ok && response.type === 'basic') {
    try {
      await cache.put(cacheKey, response.clone());
    } catch (err) {
      console.warn('[SW] Could not cache', request.url, err);
    }
  }
  return response;
}

// ─── Lifecycle ───

self.addEventListener('install', (event) => {
  event.waitUntil(precache());
  self.skipWaiting();
});

self.addEventListener('activate', (event) => {
  event.waitUntil(
    (async () => {
      const names = await caches.keys();
      await Promise.all(names.filter((n) => n !== CACHE_NAME).map((n) => caches.delete(n)));
      await self.clients.claim();
    })()
  );
});

/**
 * Populate the cache at install.
 *
 * The fallback is essential, but a failure there must not abort the install —
 * a worker without a fallback is still better than no worker. The shell
 * precache is best-effort: if it fails, the router caches the shell the first
 * time the user opens that route online.
 */
async function precache() {
  const cache = await caches.open(CACHE_NAME);

  try {
    await cache.add(new Request(CONFIG.fallback, { cache: 'reload' }));
  } catch (err) {
    console.warn('[SW] Could not precache fallback', err);
  }

  await Promise.allSettled(CONFIG.shellRoutes.map((route) => precacheShell(route, cache)));
}

/**
 * Cache one shell document plus the hashed chunks it references.
 *
 * LIMITATION — stated here because it is easy to mistake for full coverage:
 * the chunk list is scraped from the shell's HTML with a regex, so it finds
 * what the document references and nothing else. Modules imported lazily at
 * runtime are not enumerated. In practice every chunk needed to render a
 * transcript is already cached by the time a user has opened one online, so
 * the only gap is a first-ever-visit-then-offline cold start. Closing that
 * properly requires a build-time asset manifest.
 */
async function precacheShell(route, cache) {
  try {
    const response = await fetch(route, { cache: 'reload' });
    if (!response.ok) return;

    await cache.put(shellKey(new URL(route, self.location.origin).pathname), response.clone());

    const html = await response.text();
    const chunks = [
      ...new Set([...html.matchAll(/\/_astro\/[A-Za-z0-9._-]+\.(?:js|css)/g)].map((m) => m[0])),
    ];

    await Promise.allSettled(
      chunks.map(async (path) => {
        try {
          const res = await fetch(path, { cache: 'reload' });
          if (res.ok) await cache.put(path, res);
        } catch {
          /* one chunk failing must not stop the rest */
        }
      })
    );
  } catch (err) {
    console.warn('[SW] Could not precache shell', route, err);
  }
}

// ─── Router ───

self.addEventListener('fetch', (event) => {
  const { request } = event;
  if (request.method !== 'GET') return;

  const url = new URL(request.url);
  if (url.origin !== self.location.origin) return;
  if (CONFIG.ignore.some((pattern) => pattern.test(url.pathname))) return;

  if (request.mode === 'navigate') {
    event.respondWith(handleNavigate(request, url));
    return;
  }

  const rule = CONFIG.assetRules.find((r) => r.test.test(url.pathname));
  const strategy = STRATEGIES[rule?.strategy ?? CONFIG.defaultAssetStrategy];
  event.respondWith(strategy(event, request, request));
});

/**
 * Navigations do not use a generic strategy: they need a three-step offline
 * fallback chain and a cache-key remap, both described below.
 *
 *   1. pathname-keyed shell, for routes in CONFIG.shellRoutes
 *   2. exact-URL entry, for any other page visited online
 *   3. the fallback document
 *
 * Step 1 is what makes offline transcripts work at all. Astro's ClientRouter
 * performs soft navigation by fetching the target HTML, so without a cached
 * shell an offline navigation fails at the document fetch — before the page's
 * own JavaScript runs, and therefore before TranscriptView can read the OPFS
 * slim cache. That failure is exactly what a browser error page looks like.
 */
async function handleNavigate(request, url) {
  const cache = await caches.open(CACHE_NAME);
  const isShell = SHELL_KEYS.has(shellKey(url.pathname));
  const key = isShell ? shellKey(url.pathname) : request;

  try {
    return await fetchAndCache(request, key, cache);
  } catch {
    // Offline, or the network refused the request.
    if (isShell) {
      const shell = await cache.match(key);
      if (shell) return shell;
    }
    const exact = await cache.match(request);
    if (exact) return exact;
    return (await cache.match(CONFIG.fallback)) ?? Response.error();
  }
}
