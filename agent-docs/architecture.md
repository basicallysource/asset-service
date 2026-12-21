# Architecture

What this service is committed to, why, and what is deliberately still missing.
Anything not written down here is not settled; anything here should be changed
by editing this document in the same change that changes the code.

## What it does

Takes a file, stores it once under a name derived from its own bytes, produces
the smaller copies a web page should actually download, and hands out URLs.

## The one idea

An asset is named after a hash of its own bytes:

```
<namespace>/<name>-<hash>.<ext>        docs/diagram-3f7a91c2b04e.png
```

The name is for humans reading a bucket listing; the hash is the part that
matters. Everything else follows from it:

- A URL is permanent and cacheable forever, because nothing else can ever be
  served under that name.
- Storing the same file twice is a no-op rather than a conflict.
- Publishing new bytes cannot break a reference to the old ones, so a caller
  never needs to be told to re-fetch or invalidate anything.
- The service computes the key. A caller proposes a namespace and a filename;
  it cannot name a key, so a name can never disagree with its content.

The one way this could go wrong is two different files sharing a hash prefix
under the same name. That is refused, loudly, in both the catalog and storage
(`ErrDigestCollision`) rather than resolved. It has never happened; the point is
that it cannot happen *quietly*.

## Committed decisions

**Go, one binary, no framework.** Routing is `net/http`'s own multiplexer;
middleware is `func(http.Handler) http.Handler`. The service is small enough
that a framework would be the largest thing in it.

**Storage is S3-compatible, and the client is written here.**
`internal/objstore` implements the three operations this service performs --
HEAD, PUT, and a query-signed GET -- over SigV4. An SDK would be a large
dependency tree for that. The signer is tested against signatures produced by an
independent implementation, and against a live provider when one is configured.

**The service hands out URLs; it does not carry bytes.** There is no proxy
path and no `Get` in the storage interface. A reader is redirected to the
object: to a public URL, or to a signed URL that expires. This is the difference
between one transfer out of storage per download and two, which is the whole
cost model of a service like this.

**SQLite is an index, not the truth.** Every fact about an asset -- content
type, size, and its digest as object metadata -- is also on the object in
storage. Losing the database costs the API key list and a listing pass over the
bucket. It cannot lose an asset. Nothing in the schema is mutable except an API
key's revocation, because assets are immutable by construction.

**Credentials are API keys with namespace scopes.** A scope is
`<action>:<namespace>`; the action is `read`, `write`, or `admin` -- the right
to hand out credentials for that namespace. Only a hash of each token's secret
is stored. A principal can only ever mint what it already administers, so no
chain of key creation widens access, and there is no hierarchy between actions:
`admin` does not imply `write`.

**Anyone can get a credential by proving who they are.** GitHub's device flow,
which suits a terminal or an agent in one: no redirect to catch, no client
secret, and the token GitHub returns is used once to ask who it belongs to and
then dropped. A self-served token is confined to a namespace named after the
account and expires.

**Limits belong to accounts, not tokens.** Minting another token must not buy
more capacity, or every limit is decoration. An account's tier -- unknown,
contributor, manager, admin, blocked -- decides the size of a file, uploads an hour, a
day and a week, bytes a day, how many live tokens it may hold, and which
content types it may store. Unknown accounts upload images and nothing else,
throttled to a day's worth of documentation work; a contributor -- an account
an operator has promoted, over the API, on the login page, or on the host --
gets five times every number, files big enough for video, and any content
type. The five-times ratio is the definition, and a test holds it. The numbers
live in `internal/policy`, in one place, so the rules can be read rather than
inferred from handlers.

**Scopes say which namespaces a credential administers; its account's tier
says whose credentials and accounts.** An admin, and a key minted on the host,
which belongs to no account, may revoke any key their scopes cover and move any
account to any tier. A manager has an admin's limits and self-served scopes, so
it uploads anywhere and mints keys for any namespace, but it revokes only keys
of its own account, and moves accounts only between unknown and contributor --
never to manager, admin or blocked, and never one that is already a manager or
an admin. A key belongs to the account that minted it, so whatever a manager
mints is held to the same rules. Those rules are in `internal/policy` too, and
each is applied in one place that the API and the login page share.

**An image claim is verified against the bytes.** The declared content type is
what image-only accounts are limited by, so the upload path sniffs the first
bytes of anything claiming to be a JPEG, PNG, WebP or GIF and refuses a
mismatch. Only those four: Go's sniffer knows them exactly, so a mismatch there
is a lie rather than a blind spot, and nothing else's claim gains meaning from
a sniff that answers "something generic".

The whole point of those limits is to make an open door safe: they are set
where ordinary work never meets them and abuse meets them immediately.

**Uploads are private by default, and public uploads require an explicit namespace allowlist.**
Omitting `visibility` on `POST /v1/assets` or `POST /v1/uploads` stores a
`private` object, so a caller that forgets to ask for privacy can never
accidentally publish an internal file. Asking for `visibility=public` is
permitted only in namespaces explicitly listed in `ASSET_PUBLIC_NAMESPACES`
(empty by default, which forbids public uploads everywhere) and is refused with
`403` everywhere else -- enforced in both the API and `assets.Service.Put`.
At the edge, `deploy/cloudflare/worker.js` mirrors this with `PUBLIC_NAMESPACES`,
refusing (`403`, `Cache-Control: no-store`, `X-Robots-Tag: noindex`) any asset
GET outside the allowlist without touching storage.

**Anonymous requests are legitimate.** Public assets are readable without a
credential; a request that *presents* a credential that does not work is
rejected at the edge. Whether a private asset exists is itself private, so an
unauthorised read gets the same 404 a missing asset gets.

**Derived forms are produced in the background, never during an upload.**
Re-encoding a large photograph takes seconds and transcoding a video takes
minutes, and an upload that waited for that would time out on a slow connection
for a reason unrelated to the upload. The asset is queued, a single worker
builds its ladder, and the manifest says whether that has finished. One worker
at a time is deliberate: this usually runs beside other services on a small
machine, and both resizing and transcoding will take every core they are
offered. Encoding is pinned to one thread for the same reason.

**The queue takes the cheapest work first.** A job carries a cost -- images,
then video, then models, as `derive.Cost` ranks them -- and is claimed by cost,
then by age. With one worker that is what keeps a thumbnail that arrives behind
a hundred minute-long slices from waiting for all of them: the slow work is not
reordered among itself, only overtaken by the work that takes a second.

**Derived images are JPEG, or PNG when the pixels need it.** WebP is roughly a
quarter smaller and that difference is real, but a page's images are things
people take away: right-click, save, open in something. A file a good number of
tools still refuse is a worse answer than a slightly larger one everything
reads. Transparency is asked of the pixels rather than the format, because a
PNG saved with an alpha channel it never uses is the common case; where it is
really used the rendition stays a PNG, since flattening onto a guessed
background is visibly wrong on any page with a dark mode.

This is also why nothing here links against anything: JPEG and PNG are the
standard library, and every decoder is pure Go. The encoder that was not cost
an outage.

**A picture is derived the way it is meant to be looked at.** A phone stores
the frame the sensor saw and an EXIF tag saying which way up it was held, and
the standard library's decoders ignore that tag entirely -- so a ladder built
straight off the pixels comes out sideways, which is how a batch of documentation
photographs once shipped on their side. `internal/imaging` reads the tag
itself, a JPEG's APP1 segment and about a screen of code, and bakes it into
each rung as it is made -- scaled as stored, then turned, which comes to the
same pixels and copies a rung rather than a whole original: every rung is
upright and nothing downstream has to know the tag exists. All eight values, mirrored ones included; anything
unreadable or absent means the pixels are already right, because turning a
picture that was up is as wrong as leaving a sideways one alone. JPEG only --
WebP can carry EXIF too, but nothing that uploads here produces a rotated one,
and that is a second container to walk for a case that has not arrived. The
original is stored byte-exact as ever; only what is derived from it turns.

**An image is measured before it is decoded, and one too large is refused.**
Decoding is where a picture's size turns into memory, and a file's size says
little about it: a 3.6 MB JPEG of a slide deck exported as one long page,
1922x34913 pixels, decodes to a hundred megabytes, and its 1600 px rung wanted
another 1.8 GB of scaler scratch -- which took down the shared machine the
worker ran on, and then, restarted, took it down again. So the header is read
first, and an image over a pixel count or a side length (64 megapixels and
20,000 px by default, `ASSET_RENDITION_MAX_MEGAPIXELS` and
`ASSET_RENDITION_MAX_SIDE`, `--max-megapixels` and `--max-side` for a worker
elsewhere) is never decoded at all. The limits are pixels rather than bytes
because pixels are what cost memory; they admit a 50-megapixel phone camera
and a long page screenshot, and refuse a deck or a panorama that no page shows
at full size anyway.

Within them, a resize is held to a fixed scratch budget. The scaler's own
buffer is 32 bytes for every destination column of every source row, so past
the budget its two passes are made separately and in strips -- along rows a
band of rows at a time, down columns a band of columns at a time. One axis
left at a scale of one is left exactly alone, so the strips need nothing from
each other and the result is the one-shot result. Go's decoders cannot shrink
while decoding, so the decoded original is still held whole; that is what the
pixel limit bounds.

A job that cannot succeed fails at once and says why. Bytes that are not what
their content type claims and images over the limit are the same case to the
queue (`derive.Permanent`): retrying cannot change them, so the job is marked
failed on its first attempt with the reason as its error, and the manifest
says `failed`. Anything else is retried, and a job that kills its worker
rather than failing is charged an attempt each time its claim comes back --
on restart, or when it goes stale -- so a poison file costs a bounded number
of crashes, never a loop.

**Video is stored as it arrives and served as something a browser should
download.** The upload is the camera's own file; the ladder is H.264 in MP4 at
a couple of widths, plus a still from a second in so a page can show something
before anyone presses play. A client tells the still from the encodes by
content type. This is the one place the service depends on a program it did not
write: there is no Go H.264 encoder worth having, so `internal/video` drives
ffmpeg, and the runtime image is Alpine with ffmpeg in it rather than a
distroless image with nothing in it. That trade is real and was made on
purpose. Where ffmpeg is absent the service still runs and video simply has no
derived forms, which is what it did before.

**A model gets a picture and the slicer's own numbers.** An STL's ladder is a
rendered PNG plus two JSON reports: what printing it costs with supports off
and with supports on, sliced under one fixed, named profile so any two reports
are ever comparable. The numbers are OrcaSlicer's own, read back out of the
3MF it exported, never an estimate. The render is pure Go and works anywhere;
slicing, like video, drives a program this service did not write -- with one
deliberate difference: OrcaSlicer is not in the serving image, so
`model.Supported` asks about the content type alone. The box that stores an
upload queues the job without asking what is installed on it, and a worker
that has a slicer (`ORCA_BIN`, `ORCA_PROFILES`) claims it. Where none does,
the job fails visibly rather than completing with the numbers missing. Both
support variants are sliced every time because grams turn on that one boolean;
a fixed pair of renditions is what keeps the queue and the manifest free of
parameters. Slicing is the one expensive thing a model upload costs, so a
deployment may turn it off (`ASSET_SLICING=false`): the claim tells the worker
to render only, no machine needs a slicer, and the manifest says why there are
no slice reports and how to store your own. The deployment decides, in one
place, rather than each worker.

**Deriving can happen on a different machine.** The queue, the bytes and every
naming decision stay here; the CPU time does not have to. `POST /v1/jobs/claim`
hands out a job and a URL to the original, the worker sends back what it made,
and `asset-service work` is that worker. This exists because the box a small
service runs on is chosen for being cheap and shared, and transcoding is the
one thing in here that will take a machine down with it -- so the box that
serves assets must never have to be the box that transcodes them. A worker in
this process and a worker on another continent go through the same
`Service.PutRendition`, so where the bytes were made cannot change how they are
stored or named.

**One place decides what has derived forms.** `internal/derive` dispatches on
content type for both questions -- may this be queued, and how is it made --
so the upload path and the worker cannot disagree about what the service can
do. A new kind of asset is a backend there and nothing else.

**Everything is stored; the appropriate minimum is served.** A file off a
camera says where it was taken, when, and what took it. The bytes are kept
exactly as they arrived -- an original is never rewritten, and that is the
whole promise of storing one -- but a public URL must not republish any of
that, so what is published is a copy without it: for an image the same pixels
with the camera's segments taken out, byte for byte rather than re-encoded, and
for a video the encodes, which are made from scratch anyway. The original of
anything that comes off a camera is stored private and reachable only through a
signed URL, the way a private asset already is, and offered only to a caller
that may read the namespace.

`internal/derive` answers "is this original withheld" for the same reason it
answers "does this have derived forms": the upload path, which decides the
ACL storage stores the object under, and the read path, which decides the URL
to hand out, must not be able to disagree. If they did, the disagreement would
be an object the whole internet can fetch. And the ACL is where it has to be
enforced -- printing a different URL leaves the object exactly as readable as
it was.

What is kept in the copy is what the picture needs: JFIF, the ICC profile,
Adobe's colour segment, and the orientation tag, which says which way up the
pixels go rather than anything about the photographer. JPEG and PNG only, for
the same reason their orientation is read and a WebP's is not. An asset with no
derived public form -- a model, an archive, a text file -- is its own
deliverable and is served exactly as it always was.

Originals stored before this was true are still public objects; nothing in the
service reaches back to them, because changing what a published URL does is an
operator's decision rather than a deploy's. `asset-service withhold
<namespace>` is that decision, one namespace at a time, and
[`operations.md`](operations.md) says what it does and does not do.

**A manifest says how big the original is.** Width and height as the picture is
looked at, measured once at upload and stored beside them -- the axes exchanged
where an orientation tag says the camera was held sideways, so the manifest and
the ladder can never disagree about the shape. It is what lets a
page reserve the right space before an image arrives, which is the difference
between a page that settles and one that jumps. Deriving it from a rendition is
not the same answer: the ladder tops out below what a camera produces, and an
asset too small to shrink has no ladder to read a shape from at all. This is
the only thing about a stored asset that is ever written after the fact, and
only because it is a property of bytes that never change -- `measure` records
it for assets stored before the service could.

**Finished work leaves a record.** The job queue forgets a row the moment it
is done -- that is what makes it a queue -- so CompleteJob and FailJob append
one line to a `derivations` table on the way out: asset, content type,
outcome, attempt count, and claim-to-finish seconds. Append-only and a few
tiny rows per day, it is the answer to "how often do we derive, how long does
slicing take, what keeps failing" (`asset-service stats`, on the host) without
a metrics stack. Logging is best-effort by design: a log insert must never
stop the queue.

**A browser another service granted something reads with a ticket, not a
credential.** A service that shares a set of files with people who have no
account here (a folder behind an access code, say) protects it as a
*resource* of an identity service, which holds which browsers were granted it.
The service binds the files to the resource (`PUT /v1/resources/{resource}/assets`,
only files in namespaces its credential may write), and sends a browser to
`/a/KEY?grant=TICKET` with a ticket the identity service minted for that
browser's grant, good for minutes and for that one file. Delivery asks
the identity service about the ticket on every request (`internal/grants`,
`ASSET_IDENTITY_URL`), and serves the file, as a signed URL that expires, only
to a ticket that holds a resource the file is bound to and names that file.
Everything else, a grant that names no file included, is the 404 a missing
asset gets, and an identity service that cannot be asked is 503, never a yes.
A browser's own long-lived credential at the identity service never names a
file, so it opens nothing here even if it leaks. Nothing about the ticket or the
answer is stored, so a grant that ends ends here on the next request. The
binding lives here, not at the identity service, because which files a
resource opens is a fact about this service's namespaces: a resource's service
can open only what it could already write, and could already publish.

**Releases are automatic and versioned by derivation.** Merging to `main` runs
the tests, builds an image, then tags the next patch version and publishes a
release naming the image digest. Hosts poll for releases and install by digest.
Nothing is hand-tagged, and a release that exists is always one whose tests
passed and whose image is in the registry.

## Layout

```
cmd/asset-service      wiring, the operator CLI, graceful shutdown
internal/config        environment -> one validated struct, once
internal/httpx         middleware and the single way to write a response
internal/auth          who is calling, and what they may do
internal/objstore      S3-compatible storage: SigV4, a client, an in-memory double
internal/catalog       SQLite: assets, renditions, the job queue, API keys
internal/imaging       bytes in, smaller bytes out -- no storage, no database
internal/video         the same for video, by driving ffmpeg
internal/model         renders and slice reports for 3D models, via OrcaSlicer
internal/derive        which of those applies, and the one place that decides
internal/identity      proving who somebody is, over GitHub's device flow
internal/grants        asking an identity service whether a browser's ticket holds a resource
internal/policy        what an account may do, in numbers, in one place
internal/assets        the domain: hash, name, store, resolve
internal/renditions    the worker that drains the queue
internal/api           routes, their access rules, and the sign-in page
deploy                 how a host runs and updates it
```

The dependency direction is one-way: `api` -> `assets` -> {`objstore`,
`catalog`}, with `httpx`, `config` and `derive` as leaves. `auth` knows nothing
about assets, `assets` knows nothing about HTTP, and `imaging` and `video` know
nothing about anything but bytes and files -- which is why the expensive part of
this service is testable without any of the rest of it.

## Not built yet, and where it goes

These are expected. Each names the seam it arrives at, so the first one does not
require rearranging the service.

**More kinds of derived form.** A PDF wants a first-page thumbnail; a zip
wants a listing. Each is a backend in `internal/derive` behind the same queue,
table and manifest, the way images, video and models already are.

**An upload page.** The login page issues tokens; it does not take files. A
page where somebody signed in drags images in, watches the ladder build, and
copies URLs out -- bulk-friendly, phone-friendly -- is a frontend over the
existing upload API and manifests, not a service change. Two things belong to
that work when it happens: a Discord identity provider (the seam below), and an
answer for HEIC, which iPhone cameras produce and the imaging package does not
read -- either the page converts before upload or `internal/imaging` learns it.

**More identity providers.** `auth.Authenticator` takes the whole request and
returns a `Principal`, and `internal/identity` proves who somebody is. A second
provider -- a session minted by another service, an OIDC token from a build --
is a new implementation of each, not a change to any handler.

**Per-asset permissions** beyond the one below. Scopes are namespace-wide,
which is the right granularity for machines. Anything finer -- this user may
see these assets -- belongs in the principal's scopes or in a check beside the
visibility check in `readable`, not in a new concept.

**Large uploads.** A body is spooled to disk and stored in a single PUT, which
is fine to a few gigabytes and simple. Multipart upload belongs in `objstore`
behind the same `Put`. A client that cannot send a large body in one request,
because a proxy in front caps it, sends it in parts (`POST /v1/uploads`): the
parts are assembled in the spool folder and the whole goes through the same
`Put`, so there is one way an asset is stored. Presigned direct-to-bucket uploads are further away
still, and deliberately: the service hashing the bytes itself is what makes a
key unable to lie, and a presigned PUT surrenders that until the service
re-reads what landed. That complexity buys nothing while the upload cap is
double-digit megabytes; it earns its keep only if single files grow past what
streaming through the service can carry.

**Deletion and garbage collection.** There is no delete, deliberately: an
immutable URL that stops working is worse than a stored file nobody references.
When storage costs enough to matter, the answer is a sweep that reports what is
unreferenced, not a delete verb on the API.

**Listing and inventory.** Rebuilding the catalog from a bucket listing is the
first real use, and it needs LIST in `objstore`.
