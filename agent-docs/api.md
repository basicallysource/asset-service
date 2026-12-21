# API

Five routes. Every response is JSON except a delivery redirect, which has no
body at all.

Failures share one shape:

```json
{"error": {"code": "not_found", "message": "no such asset"}}
```

`code` is stable and meant to be branched on: `bad_request`, `unauthorized`,
`forbidden`, `not_found`, `conflict`, `too_large`, `internal`, `unavailable`.

Every response carries `X-Request-Id`. Send your own and it is reused, so one
id can follow a request across services.

Every response is `Cache-Control: no-store` except a delivery redirect. That
matters more than it looks: a key ends in the asset's own extension, so
`/v1/assets/docs/diagram-3f7a91c2b04e.png` looks like an image to a CDN, which
will otherwise cache it -- and a manifest that says renditions are still being
built would keep saying so long after they were done.

## Authentication

```
Authorization: Bearer asset_<id>_<secret>
```

A key holds scopes of the form `<action>:<namespace>` -- `write:docs`,
`read:*`, `admin:docs`. The actions are `read`, `write`, and `admin`, which is
the right to mint and revoke credentials for that namespace. There is no
hierarchy between them.

A request with no credential is anonymous, which is enough to read anything
public. A request with a credential that does not work is rejected immediately,
on any route.

To get a credential, see [uploading.md](uploading.md), or the routes below.

## POST /v1/auth/github/start

Begins a sign-in. No credential needed; rate limited per caller.

Returns `device_code`, `user_code`, `verification_uri`, `expires_in` and
`interval`. Show the person the code and the URL.

`501` means this service was started without a GitHub client id and issues no
credentials of its own.

## POST /v1/auth/github/token

Body: `{"device_code": "..."}`.

`202 {"status":"pending"}` means keep waiting; poll no faster than `interval`,
and slow down further on `{"status":"slow_down"}`. `201` returns the token, the
account it belongs to, the namespace it may write to, and the limits it is held
to. `400` means the code expired.

## POST /v1/keys

Mint a credential. Body: `{"name": "...", "scopes": ["write:docs"],
"expires_in_days": 90}`. Requires `admin` on every namespace named in `scopes`
-- a key can only ever grant what its creator already administers. The token is
in the response and nowhere else.

## GET /v1/keys

Lists the keys the caller may revoke. Others are not shown.

## POST /v1/keys/{name}/revoke

Makes a key stop working, at once. A key the caller may not administer answers
`404`, the same as one that does not exist. A manager, and any key a manager
minted, administers only keys of its own account.

## POST /v1/assets

Upload. The body is the raw file; there is no multipart form.

| Parameter | | |
|---|---|---|
| `namespace` | required | Lowercase letters, digits and dashes, and not one of this service's own route names (`v1`, `a`, `login`, `healthz`, `readyz`) -- those are refused so that assets and the API can share a hostname. The unit access is granted over. |
| `filename` | required | The original name. Used for the readable half of the key and kept in the manifest. |
| `visibility` | optional | `private` (default) or `public`. `public` is allowed only in namespaces listed in `ASSET_PUBLIC_NAMESPACES`. |

`Content-Type` on the request becomes the asset's content type. If it is absent
or `application/octet-stream`, it is inferred from the extension.

Requires `write:<namespace>`.

```sh
curl -X POST --data-binary @diagram.png \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: image/png" \
  "https://assets.example.com/v1/assets?namespace=docs&filename=diagram.png"
```

`201` when this call stored the asset, `200` when it was already there -- the
same manifest either way, and `Location` names the asset. Uploading the same
bytes again is not an error and stores nothing new.

Other answers: `400` unusable namespace, filename, visibility or empty body;
`401` no credential; `403` no write scope for that namespace, or `visibility=public`
for a namespace not in `ASSET_PUBLIC_NAMESPACES`; `409` the key
already holds different bytes (a hash prefix collision, which is refused rather
than resolved); `413` past the configured size limit.

## POST /v1/uploads, PATCH /v1/uploads/{id}, POST /v1/uploads/{id}/finish

The same upload as `POST /v1/assets`, sent in parts, for a client whose
requests pass through a proxy or CDN that caps a request body below the size
of the file (Cloudflare's free plan stops at 100 MB). Finishing stores the
assembled bytes exactly as one body would be stored: the same checks, the same
key, the same manifest.

Open the upload with the parameters and `Content-Type` of `POST /v1/assets`,
no body, and `Upload-Length` set to the whole size in bytes. The size and type
are checked against the caller's limits now, so a file that would be refused is
refused before any of it is sent. `201` answers `{"id", "offset", "length",
"expires_at"}`, with `Location` naming the upload.

Send the bytes in order with `PATCH /v1/uploads/{id}`, each body the next part
and `Upload-Offset` saying where it starts. `204` answers with `Upload-Offset`
at the new end. A part lands whole or not at all, so a part whose request
failed is sent again at the same offset. `409` says the offset is not where the
upload stands, and its `Upload-Offset` says where it does; `413` says the part
goes past `Upload-Length`.

`POST /v1/uploads/{id}/finish` stores it and answers as `POST /v1/assets` does;
`409` until every byte is there. After that the upload is gone.

```sh
id=$(curl -s -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: video/mp4" \
  -H "Upload-Length: $(wc -c < clip.mp4)" \
  "https://assets.example.com/v1/uploads?namespace=media&filename=clip.mp4" | jq -r .id)
split -b 50m clip.mp4 part- && offset=0
for p in part-*; do
  curl -s -X PATCH -H "Authorization: Bearer $TOKEN" -H "Upload-Offset: $offset" \
    --data-binary @"$p" "https://assets.example.com/v1/uploads/$id"
  offset=$((offset + $(wc -c < "$p")))
done
curl -s -X POST -H "Authorization: Bearer $TOKEN" "https://assets.example.com/v1/uploads/$id/finish"
```

Only the credential that opened an upload may add to it or finish it; to any
other it is a `404`. One caller may have four open at once (`429` past that).
An upload nobody adds to for an hour is dropped, and a restart drops every open
one: the client opens it again.

## GET /v1/assets/{key}

The manifest. Public assets need no credential; private ones need
`read:<namespace>`.

```json
{
  "key": "docs/diagram-3f7a91c2b04e.png",
  "namespace": "docs",
  "digest": "sha256:3f7a91c2b04e...",
  "size": 48213,
  "content_type": "image/png",
  "width": 1600,
  "height": 1200,
  "filename": "diagram.png",
  "visibility": "public",
  "created_at": "2026-08-21T04:12:07Z",
  "url": "https://cdn.example.com/docs/diagram-full-9a3c.png",
  "url_expires": false,
  "renditions_status": "ready",
  "renditions": [
    {"name": "w320", "content_type": "image/webp", "width": 320, "height": 240,
     "size": 18204, "url": "https://cdn.example.com/docs/diagram-w320-8c1d.webp"},
    {"name": "w640", "content_type": "image/webp", "width": 640, "height": 480,
     "size": 49118, "url": "https://cdn.example.com/docs/diagram-w640-2b7f.webp"},
    {"name": "full", "content_type": "image/png", "width": 1600, "height": 1200,
     "size": 48160, "url": "https://cdn.example.com/docs/diagram-full-9a3c.png"},
    {"name": "original", "content_type": "image/png", "size": 48213,
     "url": "https://storage.example.com/docs/diagram-3f7a91c2b04e.png?X-Amz-Signature=...",
     "url_expires": true}
  ]
}
```

`width` and `height` are the original's own pixel size, present for the kinds
of asset that have one. Use them to reserve space before the bytes arrive --
`<img width height>` or an `aspect-ratio` box -- so the page does not jump when
they do. Take them from here rather than from a rendition: the ladder tops out
below what a camera produces, and an asset too small to shrink has no ladder to
read a shape from. Zero means the service could not measure it.

`renditions` is the ladder: every form of this asset that can be fetched,
smallest first, with the largest last. Walk it for the first rung wide enough
for where you are showing the image, and fall back to the last entry. Read it
rather than assuming what is in it -- an image too small to shrink usefully has
a ladder of one.

`full` is an image at the size it was uploaded, with what the camera wrote into
it -- where it stood, when, which phone -- taken out. The pixels are identical:
this is a byte-level strip and not a re-encode, so it costs no quality. It is
what a page should publish at full resolution.

`original` is the bytes exactly as uploaded. For anything that comes off a
camera -- images and video -- it is offered only to a caller that may read the
namespace, over a URL that expires, and its entry carries `"url_expires": true`.
Do not publish or cache that URL. An anonymous reader does not see the entry at
all, because a public asset's original still says where its photographer stood.
Everything else -- a model, an archive, a text file -- is its own deliverable
and its `original` is public and permanent, as before.

An image's rungs are JPEG, or PNG where the image really uses transparency. A
video's are H.264 in MP4, plus one still named `poster`. **Tell them apart by `content_type`, not by name**: the poster has a
width like any other rung, and treating it as a video would hand a browser an
image where it expected something to play.

A model (an STL) has a `render` picture and, where the deployment slices,
`slice` and `slice-support` reports. Where it does not (`ASSET_SLICING=false`)
the manifest carries `"slicing"`, a sentence saying so and how to supply the
reports yourself: slice the model and store each report as the rendition
`slice` or `slice-support` with `POST /v1/jobs/renditions`, as an admin of the
namespace. The field is absent on a deployment that slices and on everything
that is not a model.

`renditions_status` says whether the ladder is finished:

| | |
|---|---|
| `ready` | Nothing more is coming. |
| `pending` | Derived forms are queued or being produced. Poll, or use what is there. |
| `failed` | Producing them was given up on. What is listed is all there will be. |
| `none` | This kind of asset has no derived forms -- an STL, a zip, a PDF. |

Images and videos are queued the moment they are uploaded, so a manifest
fetched straight after an upload usually says `pending`. An image takes
seconds; a video is transcoded one at a time and takes as long as that takes.

Nothing is ever upscaled. An image's rungs stop below its own width, because a
WebP the same size as the original is not worth the bytes. A video's go up to
and including its own width, and a video narrower than every configured width
gets one encode at its own size, because for video the saving is the bitrate
rather than the pixel count -- a minute off a camera is tens of megabytes and
the same frames re-encoded are a tenth of that. Either way there is a poster,
so a page can show something without downloading a video at all.

`url` is the form of this asset that may be published: `full` for an image off
a camera, the widest encode for a video, and the bytes as uploaded for
everything else. It is empty until there is one, which for a camera upload
means until `renditions_status` is `ready` -- the original is never the
fallback, since withholding it is the point. `url_expires` says whether `url`
is stable or time-limited: a stable URL can be kept forever, an expiring one
must be fetched again rather than cached, and only a private asset's is
expiring.

## GET /a/{key}

`302` to the published form, with no body -- the same URL a manifest's `url`
gives. Public assets redirect to a durable URL and may be cached for a day;
private assets redirect to a signed URL and are `private, no-store`.

A camera upload whose published copy is not built yet answers `404` rather than
redirecting to the original. Poll the manifest until `renditions_status` is
`ready`.

Use this when you want one permanent address to hand around. Use the `url` from
a manifest when you can, since it skips the extra round trip.

A private asset that the caller may not read answers `404`, the same as one that
does not exist.

## POST /v1/jobs/claim

Take the oldest job that is due. `200` returns the asset's key, content type
and a `source_url` to read the original from, plus `"no_slicing": true` on a
model of a deployment that does not slice (render it, do not slice it); `204`
means there is nothing to do. Requires `admin:*` -- a worker decides what an asset's smaller copies look
like, which is not something a write scope buys.

A claim is not a lease you renew. Go quiet for half an hour and the job is
offered to somebody else, because a worker on another machine can die without
anything here noticing.

## POST /v1/jobs/renditions

Store one derived form. Query: `key`, `name` (`w640`, `poster`), `width`,
`height`, `ext`. The body is the raw bytes and `Content-Type` is what they are.
Requires `admin` on the key's namespace.

The key is computed here from the bytes, exactly as it is for an upload: a
worker can no more name an object than an uploader can.

## POST /v1/jobs/finish

Close a claim. Query: `key`. Body, optional:
`{"error": "...", "permanent": true}`. No error means it worked. An error puts
the job back for another attempt unless `permanent` says the bytes will never
derive -- they are not what they claim, or the image is larger than the worker
may decode -- in which case the job is failed at once, with the error as its
reason, and the manifest says `failed`.

## GET /healthz, GET /readyz

`healthz` says the process is up and answers without touching anything else.
It is what a supervisor should restart on.

`readyz` also checks that the catalog opens and that storage answers with the
credentials it was given, which is what a deploy and an external monitor should
watch: a process can be running while the storage behind it is unreachable, and
`healthz` would still say yes. Match on `"status":"ready"` rather than on the
status code alone.

The storage half of `readyz` is checked at most once every few seconds and the
answer is shared. The route is unauthenticated, because a monitor is the point
of it, and without that window a flood of cheap requests here would become a
flood of expensive ones against the object store.

## PUT /v1/resources/{resource}/assets

Binds assets to a resource of an identity service, so a browser that resource
was granted to may read them with a ticket (below). Needs a credential that may
`write` every listed asset's namespace; an asset it may not write, or that does
not exist, is `404`. Body: `{"assets": ["docs/package-3f7a91c2b04e.zip", ...]}`,
at most 1000. The list replaces the resource's bindings in the namespaces the
caller may write; bindings in other namespaces stay. Answers
`{"resource": "...", "assets": [...]}`. `GET` on the same path lists the
resource's assets the caller may read.

A resource is 1 to 128 letters, digits, dots, colons, underscores or hyphens,
named by the service that owns it.

## GET /a/{key}?grant={ticket}

Delivery for a browser another service sent, with a ticket that service got
from the identity service (`ASSET_IDENTITY_URL`) for one browser's grant. The
asset is delivered, as for a reader, when the identity service says the ticket
holds a resource the asset is bound to and was minted for this asset (its
`item` is the asset's key). Every other answer is `404`, like a missing asset,
a grant that names no asset included; `503` when the identity service cannot
be asked. A public asset needs no ticket. A ticket reads nothing but `/a/`.
