# Sonarr integration

Marauder can **automatically take over monitoring** of updateable forum-tracker
topics that Sonarr grabs. This closes the one gap in the *arr workflow for
forum trackers like RuTracker, Kinozal, and NNM-Club: a "release" there is an
**updateable forum topic** whose `.torrent`/infohash changes over time as new
episodes are added, and Sonarr — built around the Torznab "one release =
one immutable file" model — can grab the initial release but can't keep
watching that topic for future updates.

With the integration enabled, the ownership model is clean:

- **Seerr / Sonarr** stay the entry point and do the initial grab.
- **Marauder** automatically takes over monitoring of the grabbed forum topic
  and pushes future torrent updates to the **same** download client and
  category Sonarr imports from — so Sonarr keeps importing completed files with
  no category/path drift.

It is configured at **Integrations → Sonarr** in the Marauder UI (admin only).

## How it works

1. A background poller reads Sonarr's grab history
   (`GET /api/v3/history/since?eventType=grabbed`) every poll interval.
2. For each grab, it reads the tracker **topic URL** from `data.nzbInfoUrl`
   (the info/details page — *not* `guid`, which for some trackers is a download
   link).
3. If the URL matches an installed Marauder tracker plugin (and is in the
   allowed-trackers list, if you set one), Marauder auto-creates a monitored
   **topic** owned by the admin, using the configured default client / category
   / download directory. The grabbed release title and torrent infohash are
   retained as tracker metadata so plugins with multiple torrent variants can
   keep monitoring the same quality/codec Sonarr selected. A later grab for the
   same Sonarr-created topic refreshes this variant metadata even when
   **Update existing topics** is disabled; that setting controls only
   client/category/path realignment. Manually-created topics are never pinned
   to a Sonarr grab as a side effect.
4. From then on Marauder's scheduler monitors that topic for hash changes and
   delivers updated torrents — exactly like a manually-added topic. Auto-created
   topics carry a **Sonarr** badge in the Topics list.

The poll is deliberately conservative:

- **Go-forward on first enable** — enabling the integration stamps the cursor
  to "now" and imports **nothing** historical, so you don't get a topic per
  past grab. New grabs flow from that point on.
- **Idempotent** — deduped by topic URL (a season-pack grab that fans out into
  N episode-history rows still creates exactly one topic), with a
  unique-constraint backstop.
- **Retry on failure** — if Sonarr is unreachable or a supported grab cannot be
  read, created, or updated, the cursor stays put. The next poll replays that
  history window; already-created topics are found by URL rather than duplicated.

## Multiple instances

Marauder supports **any number of Sonarr instances** — e.g. one Sonarr for
regular TV and a separate one for anime, each with its own download client,
category, save path, allowed-tracker set, and **independent history cursor**.
Each instance polls on its own interval and is enabled/disabled independently.

In the Marauder UI, open **Integrations → Sonarr** (admin only). You'll see a
card per configured instance with its status (**Active**, **Paused**, or
**Draft**), and an **Add instance** button. Each card lets you enable/disable,
test, edit, or delete that instance.

A new instance defaults to **disabled** ("Draft") so you can fill it in and
**Test connection** before it starts polling — flip **Enable** when ready.

## Configuration

Each instance has these fields:

| Field | What it does |
|---|---|
| **Name** | A label to tell instances apart (e.g. `TV`, `Anime`). |
| **Enable integration** | Turns this instance's poller on. |
| **Sonarr URL** | This Sonarr's base URL, reachable from the Marauder backend (e.g. `http://sonarr:8989` on the same Docker network). |
| **API key** | Sonarr → Settings → General → API Key. Stored encrypted at rest; never returned by the API (the UI shows only whether one is set). Leave blank when editing other fields to keep the stored key. |
| **Test connection** | Verifies the URL + key against Sonarr's `system/status`. |
| **Poll interval** | How often to check this Sonarr's grab history (minimum 60s). |
| **Allowed trackers** | Optional allow-list of tracker plugins to auto-import. Leave all unchecked to allow every supported tracker. |
| **Default client / category / download dir** | Applied to every topic this instance auto-creates. Point these at the **same** qBittorrent + category this Sonarr imports from (e.g. `tv-sonarr`) so Sonarr keeps importing Marauder's future downloads. |
| **Replace previous version by default** | `default_replace_on_update`: **Automatic** (`null`, on for Sonarr-created topics), **On**, or **Off** for newly created topics. |
| **Delete the old files by default** | Retained in the configuration API for compatibility, but ignored for Sonarr-created topics: their old files are always kept. |

Sonarr-created topics replace old torrent registrations by default without
deleting files. An instance can turn replacement off. Existing Sonarr-created
topics are moved to this safe policy by the database migration. A scheduler
guard keeps their files even if an older or manually changed topic row still
has `replace_delete_data=true`. **Realign existing topics to these defaults**
controls only the client, category, and directory.

For growing season packs, keep the client category and save path consistent so
the new torrent can recheck and reuse the downloaded episodes. If a qBittorrent
base folder is not configured, Marauder sends the category without a relative
`savepath` and lets qBittorrent use that category's configured save path.
See [Replace previous version on update](replace-on-update.md#defaults-for-new-topics).

## Calendar-driven season checks

### Documentary extras in Jellyfin

Sonarr cannot import a documentary that is absent from its episode catalogue.
Marauder can instead hardlink a **fully downloaded** video with an explicit
documentary marker (`Film.o.filme`, `making of`, `behind the scenes`, or
`featurette`) into the linked series' `behind the scenes` folder. The source
stays in qBittorrent; deleting the torrent's data later leaves the library
link intact. Other unlisted videos remain warnings for manual review. This
is separate from Sonarr's episode import and quality profile.

This feature is off until `MARAUDER_SONARR_EXTRAS_ROOT` is set to an absolute
path containing both downloads and series on the same filesystem. The backend
needs that root mounted read-write at the same path. For the source-based
stack, copy `deploy/docker-compose.extras.yml.example` to
`deploy/docker-compose.extras.yml`; `deploy/update.sh` loads the local
override automatically. If Sonarr reports container paths such as `/downloads`
and `/series`, set `MARAUDER_SONARR_EXTRAS_PATH_MAP` to
`/downloads=/mnt/hdd-storage/downloads;/series=/mnt/hdd-storage/series`.
The root and mapping belong in local `deploy/.env`, which is ignored by Git.
If the mount or mapping is wrong, Marauder leaves the file untouched and shows
a warning. Hardlinks require downloads and series to share a filesystem.

For new Sonarr Grab events that include an `episodeId`, Marauder resolves the
episode through Sonarr and stores the instance, series, season, and first
grabbed episode in `sonarr_topic_schedules`. This link survives restarts. A
failed episode lookup or database write leaves the Grab cursor unchanged so
the link is retried without creating a second topic.

Before auto-creating a topic, Marauder checks the grabbed episode, its series
status, and the series' episode dates. It accepts only a continuing/upcoming
series and its current season, including a torrent that contains just that
season. A season remains current through its last air date; an announced next
season becomes current afterwards. Grabs for ended series, older seasons, or
records without an episode ID are skipped. Sonarr API errors leave the Grab
cursor unchanged for retry. Existing and manually linked topics are unaffected.

On every enabled-instance poll, Marauder reads `/api/v3/calendar` for a rolling
180-day window and `/api/v3/episode?seriesId=…` for each linked series. The
full episode list confirms imports and covers postponed dates or missing
episodes outside the calendar window. Calendar/API errors retain the last
stored schedule and are retried on the next poll. If a stored air date arrives
while Sonarr is unavailable, Marauder starts checks from that cached date;
the next successful sync can apply a postponed date.

The season topic waits until the `airDate` calendar day. Once any episode on or
before that day is missing an imported file, it checks the tracker every 30
minutes, even after the torrent updates. It waits for the next episode only
when **all** currently aired episodes have `hasFile=true` and a nonzero
`episodeFileId` in Sonarr. Several episodes airing on one day must all be
imported. A postponed date moves the next check. After all known episodes in
the season are imported, the torrent is parked while the instance continues
calendar polling; a later Grab can associate the same URL with a new season.

Pausing a topic manually still suppresses checks; resuming it follows the
stored Sonarr schedule. Disabling an instance also suppresses its linked
topics' checks. Ordinary topics keep their configured check interval and
backoff. The Topics page shows a linked topic's state, next episode date, and
next check time.

### Manual season links and selective downloads

The Add and Edit topic forms can link a topic to an enabled Sonarr instance
owned by the current user, a series in its library, and a season. The link
uses the same durable calendar schedule as a Sonarr Grab. A new linked topic
is parked until its schedule is saved, so the first torrent cannot be
submitted before its Sonarr identity is known. A later Grab for the same URL
reuses the topic without overwriting the manual link or client settings.
Existing topics can be linked in place.

Linked topics require qBittorrent and safe replacement: the old torrent
registration is removed only after a successful new add, without deleting
downloaded data. With **Download only new files** enabled, Marauder reads
Sonarr's imported episodes, matches them to torrent filenames, adds the
torrent stopped, skips files whose episodes are all imported, then starts
the wanted files. It recognises S01E01, 1x01, season folders with E01, and
explicit multi-episode or range names. Unknown or contradictory files keep
the torrent stopped and show a warning on the topic. Ordinary topics retain
their existing update policy.

For a completed file whose release title does not match the linked series,
Marauder asks Sonarr's manual import API to evaluate it with explicit series
and episode IDs. It queues the import only after qBittorrent reports that
exact wanted file complete, Sonarr's decision has no rejection other than
the title mismatch, and the linked series' quality profile allows the file.
Copy mode keeps the download and delegates hardlink creation to Sonarr's
media management setting. Import attempts are deduplicated in the database
and retried after 30 minutes if Sonarr has not confirmed the episode file.
A multi-episode file overlapping an already imported episode remains for
manual review to avoid replacing library data. Sonarr must be able to see
the qBittorrent download through its configured category and remote path
mapping; otherwise Marauder shows a warning.
Downloaded video extras that Sonarr does not identify as episodes also stay
in the download folder for manual review. Marauder keeps their warning visible
after the main episode imports; it does not assign an unknown video to an
episode or copy it into the library automatically.
A filename such as `S01E09` is not enough when Sonarr's series catalogue has
no episode 9: Marauder reports the missing episode instead of associating the
file with another episode.

For Sonarr topics created before the calendar migration, Marauder searches Grab
history from their creation dates and links matching URLs to their instance,
series, and season. A completed history scan with no match is retried after
six hours. An unmatched topic keeps its previous schedule until a later Grab
provides an episode ID. Very large history windows can exceed the Sonarr
client's 16 MiB response limit and require a later Grab to link the topic.

Each instance lives as its own row in the database (encrypted API key) and is
editable at runtime — no restart, no env vars. Changes take effect on the next
poll tick. **Go-forward on first enable** applies per instance: enabling an
instance stamps *its* cursor to "now" and imports nothing historical.

## Trying it out

The dev overlay bundles a ready-to-use *arr stack
(`deploy/docker-compose.dev.yml` starts Prowlarr + Sonarr + FlareSolverr), and
`deploy/docker-compose.arr.yml` attaches the same stack to an **already-running**
Marauder so you can add it without rebuilding. See
[deploy/docker-compose.arr.yml](../deploy/docker-compose.arr.yml) for the
attach-to-existing flow.

## Notes

- **Sonarr must actually grab.** The integration reacts to Sonarr's *grabbed*
  history — it doesn't search or grab on its own. In the normal Seerr → Sonarr
  flow, "search on add" produces the grab automatically.
- **Russian-only / anime releases sometimes fail Sonarr's auto-grab** with
  "Unable to parse release" (the title doesn't map to Sonarr's episode model).
  Those releases still exist on the tracker — use Sonarr's **Interactive
  Search** and grab one manually (Sonarr will ask to override the rejection).
  Marauder picks up the resulting grab the same way.
- **Credentials.** Auto-created topics for trackers that need a login (e.g.
  Kinozal, RuTracker) won't be able to download until you add that tracker
  account under **Accounts**; the topic is still created and the scheduler
  surfaces the missing-credential state. RuTracker can fall back to the
  public topic magnet without an account, but that magnet carries no announce
  URL, so add the account to get the real `.torrent`.
- **Owner.** Auto-created topics are owned by the admin who saved the instance
  (falling back to the first admin), since the poller runs headless.
