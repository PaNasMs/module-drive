# PaNas Drive server

PaNas Drive synchronizes selected folders on a [PaNasMs](https://github.com/PaNasMs/panasms) NAS.
Install the signed package for your architecture through Modules. The server requires
core 0.2.41 or later in the 0.2 series. Open **Sections → PaNas Drive** or
visit `/drive/overview`. The NAS panel manages synchronization. Use the download link in
**Overview** or **Devices** to open [desktop releases](https://github.com/PaNasMs/drive-client/releases)
for Linux, Windows and macOS.

Files stay in their original folders. A sync request can see changes made through
Files, SMB or the local filesystem. Each device uses its own revocable credential
for one folder. For remote use, provide a verified HTTPS address through your own
reverse proxy or private network. The module needs no central relay and opens no
TCP port. Keep device management on a trusted network. A public proxy for sync
only needs the exact device route.

## Use the NAS panel

1. Open **Folders** and choose a writable subfolder. Administrators can also
   browse data volumes. Adding a folder leaves existing files in place.
2. Select **Connect device**, name the device and confirm the folder.
   Copy the token before closing the dialog. **Devices** shows the API address.
3. Review changes and conflicts in **Overview** and **Activity log**. The log
   keeps the last 100 events for your account. Counts cover Drive operations
   recorded since the panel was installed. They exclude successful reads.
4. Open **Version history** for a folder. Select a saved file and review the
   target before restoring it. For versions written before 0.2.0, search by
   the exact original path relative to the selected folder.
5. Set upload and storage limits under **Settings**. The limits apply separately
   to each of your folders. Revoke every device for a folder before removing
   it from Drive. Removal leaves the files, saved versions and index on disk.

The panel uses session-authenticated endpoints below `/api/v1/module-api/drive/`.
GET `panel` returns the account overview, folders, devices, events and settings.
POST `folders` takes `folder` (absolute path). DELETE `folders` takes its `id`.
POST `history` takes the folder `id`, optional relative `path` and page `offset`.
When `more` is true, use the returned offset for the next page. POST `restore`
takes the folder `id`, `path`, saved version ID in `version` and current
`revision` (empty for a missing file). POST `settings` takes `maxUploadGiB`,
`budgetGiB`, `keepVersions` and an optional `previous` settings object to detect
concurrent edits.

## Enroll and revoke a device

Use a signed-in panel session for `/api/v1/module-api/drive/devices`. The core
provides the username. Send JSON, the matching Origin and `X-PaNasMs-Request: 1`
on mutations. Use a separate credential for each device and folder pair.

- POST accepts `{"name":"Laptop","folder":"/srv/data/Documents"}`. Choose an existing,
  writable subdirectory under a home or data volume in /home, /srv, /mnt or /media.
  The response contains a device record and a one-time display of its token.
  Save the token in the system key store. A token grants read and write access.
- GET lists your device IDs, names, folders and registration times. It omits tokens.
- DELETE accepts `{"id":"<device ID>"}`. Revocation waits for accepted operations
  and prevents new ones. Previously downloaded files stay on the device.

The module keeps token digests and grants under `/var/lib/panasms-drive` with
root-only permissions. Each operation checks the current panel account and runs a
worker with that user's Linux credentials. A changed account identity or epoch
requires enrollment again. Revoke devices before uninstalling. A reinstall may
reuse persistent grants.

## Synchronize

Send JSON to `POST /api/v1/drive/sync`. Include `Authorization: Bearer <token>`,
`Content-Type: application/json`, `X-PaNasMs-Request: 1` and the matching Origin.
Omit cookies and query parameters.

Use HTTPS for internet access. With a reverse proxy, use HTTPS to the NAS too.
The updated core allows direct HTTP from private IPv4 addresses, IPv6 unique
local addresses and loopback. Older builds allow HTTP only on loopback.
HTTP sends files and credentials in clear text. Use it only on a trusted LAN.
Keep the HTTP listener private. The core rejects plain HTTP with forwarding
headers, but a proxy that removes all such headers can appear local.

Use Drive 0.1.1 or later. The core verifies the grant over the module
socket before it accepts a sync body. Drive checks the grant again before
file access. Version 0.1.0 lacks this preflight and cannot sync with this core.

Use relative paths with slash separators. Revisions and IDs are opaque strings.
Timestamps ending in Ns and version timestamps are Unix nanoseconds. Treat
omitted arrays as empty, omitted flags as false and absent data as zero bytes.

| op | Request and result |
| --- | --- |
| changes | Start with `{"op":"changes"}`. Persist the returned cursor after processing the page. Send it as `cursor` on the next call. Continue while `more` is true. |
| read | Send path, revision and byte offset. Decode base64 data, verify the chunk's SHA-256 and continue at the returned offset until done. |
| mkdir | Send a new path. Create parents first. |
| move | Send path, revision and to. The destination must be absent. |
| upload | Send path, size, lowercase SHA-256 of the entire file, offset and base64 data. Include the current revision for a replacement. Each decoded chunk can contain up to 4 MiB. |
| status | Send the same path, size, sha256 and base revision. Resume at the returned offset. A matching published file returns done. |
| commit | Send the same upload identity without data. Empty files need only commit. The server verifies the digest before publishing. |
| cancel | Discard the pending bytes for that device and upload identity. |
| delete | Send path and revision. Files move into history. Directories must be empty. |
| versions | Send path. The response lists the saved versions at this path, newest first. |
| restore | Send path, version ID in `version` and the current revision if replacing a file. Restore a deleted file by omitting revision. |

Example request sequence for a new file containing the three bytes `abc`.

```json
{"op":"upload","path":"example.txt","size":3,"sha256":"ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad","offset":0,"data":"YWJj"}
```

```json
{"op":"commit","path":"example.txt","size":3,"sha256":"ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"}
```

A 409 means the client must reconcile. Preserve a local edit under a separate
name and compare it with the latest NAS revision before retrying. Never retry
a delete with a newer revision automatically. On a lost response check status
or refresh the index. On 410 discard the cursor and compare a fresh snapshot
before applying any deletions. Stop on access or storage errors. Retry 429
and 503 with backoff.

## Sharing folders with Cloud Sync

Update Cloud Sync to 0.1.53 or later first. You can select your home directory
in Drive and keep existing Cloud Sync tasks inside it. Drive skips hidden entries
directly under your home, Git metadata and reserved PaNasMs files. Other hidden
files inside ordinary subfolders stay visible. Review the folder before granting
access to a device.

Drive reads the local task paths and directions from the same Linux user's
running Cloud Sync worker. It protects task roots and their parents against
moves and deletion. Cloud-to-NAS copies are read-only through Drive. GitHub tasks
allow writes when you enable auto-push for the checked-out branch. Only
edits and deletions to tracked files go to GitHub. New files stay local. Keep both services running for these checks.

Two-way folders allow edits in either direction. A deletion can propagate to
the cloud. The Cloud Sync account policy applies to simultaneous edits on the
NAS and in the cloud. A Drive client with a stale revision must handle 409.
During a transfer, requests that need the busy folder can return 503. Retry
with backoff and the same cursor or revision. A scan that encounters a lock
returns no changes. Other folders remain available for individual operations.

## Storage and limits

Drive scans metadata on each changes request. No timer wakes idle disks.
A compact journal keeps the latest state per path and deletion records,
with up to 512 entries per response. A move preserves the file ID and
appears as a deletion and a new path. A replacement can change the file ID.
An incomplete scan publishes no changes. The device must re-enroll if
the selected root or its private directory changes identity.

The hidden `.panasms-drive-<uid>` directory on that volume contains the
index, pending uploads and saved versions. Cloud Sync 0.1.53 and later automatically skip it. Exclude it from other sync jobs.
Keep it private. The server saves versions for replacements and deletions
made through Drive. External changes between scans can go unobserved.
History follows the original path. Recover files into an existing parent.
Keep a separate backup for disk failures.

This release targets regular files and directories on Linux filesystems with
openat2 and renameat2 support. Links, special files, nested mounts and reserved
`.panasms-` paths are unsupported. An unsupported entry can block a scan.
Published files start with private permissions. The folder limit is 100,000
live entries with a 96 MiB index. Uploads are limited to 64 GiB each.
Staging and history share a 128 GiB budget per user and folder. A full
budget stops new writes with 507. Cancel unused uploads. By default Drive keeps every version. A nonzero limit
keeps up to 1,000 versions per file. After the next successful replacement or
deletion, Drive removes older versions of that file beyond your limit.
A settings change alone never deletes existing history. Each worker has 110 seconds for one request, including a scan
or final digest check. Large folders and files need testing on the target NAS.

## Development

Use Node.js 24 and Go 1.26 or newer on Linux. Run `sh scripts/build.sh` for race tests, vet,
a static server binary and an unsigned archive for the current architecture.
Tag builds publish both architectures. The [registry](https://github.com/PaNasMs/module-registry)
verifies and signs release payloads.
