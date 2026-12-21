// Serve public assets from the same hostname as the API.
//
// Without this, a public URL names the bucket: something like
// `<bucket>.<region>.<provider>.com/<namespace>/<file>`. That works, and it
// is what the service hands out by default, but it puts a provider's hostname
// in every page that shows an image and makes moving providers a rewrite of
// every URL ever published.
//
// This puts them on your own hostname instead. It is a pass-through, not a
// store: a request for an asset in an explicitly allowlisted public namespace
// is fetched from the bucket origin and returned, and everything else goes to
// the service as before. Which is which is decided by the first path segment
// -- the service refuses its own route names as namespaces, so the two can
// never mean the same thing.
//
// Only namespaces listed in PUBLIC_NAMESPACES are served here. Any other
// two-segment path is refused with 403 and Cache-Control: no-store without
// contacting the bucket, so private namespaces can never be fetched or cached
// at the edge. Leaving PUBLIC_NAMESPACES empty refuses all asset fetches
// (fail-closed).
//
// The bytes are immutable (a key contains a hash of the content it names), so
// the edge may keep 2xx responses forever and a hit never reaches the bucket
// at all. Error responses (4xx/5xx) are never cached.
//
// Deploy: set ASSET_ORIGIN in wrangler.toml to the bucket's direct origin
// (avoid a second CDN layer in front of the bucket so ACL changes take effect
// without waiting on a separate cache), set PUBLIC_NAMESPACES to the
// comma-separated list of public namespaces, route the Worker at your asset
// hostname, and set the service's ASSET_PUBLIC_BASE_URL to that hostname.

// The service's own top-level routes. Kept in step with ReservedNamespaces in
// internal/assets/key.go, which refuses these as namespaces.
const SERVICE_ROUTES = new Set(['v1', 'a', 'login', 'healthz', 'readyz']);

// A year. Safe because a key names its own content: these bytes cannot change.
const IMMUTABLE = 'public, max-age=31536000, immutable';

export default {
	async fetch(request, env, ctx) {
		const url = new URL(request.url);
		const segments = url.pathname.split('/').filter(Boolean);

		const isAsset =
			(request.method === 'GET' || request.method === 'HEAD') &&
			segments.length === 2 &&
			!SERVICE_ROUTES.has(segments[0]);

		// Anything that is not an asset is the service's: the API, the sign-in
		// page, the health checks. Fetching the request as it stands reaches
		// the origin without coming back through this Worker.
		if (!isAsset) return fetch(request);

		const publicNamespaces = parseNamespaces(env.PUBLIC_NAMESPACES);
		if (!publicNamespaces.has(segments[0])) {
			return new Response('Forbidden', {
				status: 403,
				headers: {
					'Cache-Control': 'no-store',
					'X-Robots-Tag': 'noindex',
				},
			});
		}

		const target = new URL(url.pathname, env.ASSET_ORIGIN);
		const response = await fetch(target, {
			method: request.method,
			headers: forwarded(request.headers),
			cf: {
				cacheEverything: true,
				cacheTtlByStatus: { '200-299': 31536000, '400-599': 0 },
			},
		});

		// Rewrite rather than pass through, so a bucket that was configured
		// with a shorter TTL does not decide how long browsers keep something
		// that can never change -- and non-OK answers are never cached.
		const headers = new Headers(response.headers);
		if (response.ok) {
			headers.set('Cache-Control', IMMUTABLE);
		} else {
			headers.set('Cache-Control', 'no-store');
		}
		headers.delete('x-amz-request-id');
		headers.delete('x-amz-id-2');
		headers.delete('set-cookie');
		headers.set('Access-Control-Allow-Origin', '*');

		return new Response(response.body, {
			status: response.status,
			statusText: response.statusText,
			headers,
		});
	},
};

// parseNamespaces splits a comma-separated PUBLIC_NAMESPACES binding into a
// set of explicit namespace names. Empty or missing means none are allowed.
function parseNamespaces(raw) {
	const out = new Set();
	if (!raw) return out;
	for (const part of String(raw).split(',')) {
		const ns = part.trim();
		if (ns) out.add(ns);
	}
	return out;
}

// forwarded keeps only the headers that change what comes back. Everything
// else -- cookies above all -- has no business reaching a public bucket.
function forwarded(headers) {
	const out = new Headers();
	for (const name of ['accept', 'accept-encoding', 'range', 'if-none-match', 'if-modified-since']) {
		const value = headers.get(name);
		if (value) out.set(name, value);
	}
	return out;
}
