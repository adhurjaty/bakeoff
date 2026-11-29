# Bakeoff

Live voting for the annual holiday bakeoff. Go backend (standard library only), plain HTML/JS frontend.

## Run locally

```sh
HOST_PIN=dev go run .     # http://localhost:8080
go test -race ./...
go run . -demo            # play a simulated contest and print each step
```

`-demo` runs a whole contest against the real contest logic and store: bad inputs, a refused submit, an edit after submitting, a double-pressed host button, then the reveal and a scoreboard. It saves the result to `./data-demo/state.json` (not the real `./data`), so you can inspect it with `jq . data-demo/state.json`. Options: `-voters N` (default 12) and `-seed N` for different random scores.

| Variable | Default | Meaning |
|---|---|---|
| `PORT` | `8080` | Port to listen on. |
| `DATA_DIR` | `./data` (`/data` in Docker) | Where saved state goes. |
| `HOST_PIN` | none | Secret for host controls. If it isn't set, host routes are disabled. |
| `CONTEST_DIR` | `$DATA_DIR/contest` | Folder holding `entries.json` and the photos. |

## Setting up a contest: bakeoffctl

`cmd/bakeoffctl` manages the server from a terminal, using the host API. It reads the host PIN from `~/.config/bakeoff/host-pin` (or `HOST_PIN`) and talks to production unless you pass `-url` (or set `BAKEOFF_URL`).

```sh
go install ./cmd/bakeoffctl      # or: go run ./cmd/bakeoffctl ...

bakeoffctl status                # contest (with teams), phase, counts; warns if the sample is running
bakeoffctl check ~/bakeoff-2026  # check a contest folder on the server, changing nothing
bakeoffctl upload ~/bakeoff-2026 # make it the running contest (no restart)
bakeoffctl backup                # download the saved state to bakeoff-state-<time>.json
bakeoffctl results results.csv   # the results CSV, after the reveal
bakeoffctl reset                 # archive every ballot and start fresh (asks first; -yes skips)
```

Before the event: put `entries.json` and the photos in a folder, run `bakeoffctl check` on it until it's clean, then `bakeoffctl upload` it and `bakeoffctl status` to confirm. Uploading is only allowed before voting opens and before anyone has entered a score, so no ballot can point at a bake that's gone; after a rehearsal, `reset` first. Open pages switch to the new contest on their own. The previous contest folder is kept on the server as `contest.old-<time>`, and the upload survives restarts and redeploys. Until a contest is uploaded, the host page shows a warning that the sample is running.

## Pages

- `/` is the voter page. It follows the contest live: "Voting will start soon", then the ballot (scores save as they're typed; submitting with a blank or invalid score shows every problem and moves to the first one), "Ballot submitted" with the voter's own totals and an "Edit my scores" button, "Voting has closed" (warning voters whose ballot wasn't submitted), and finally the results, starting on the overall winner with the team revealed; Next, Back, a swipe or the arrow keys step through the three category winners. A "Reconnecting…" banner shows if the connection drops, and the page catches up on its own.
- `/host` is the host page, for a laptop or projector. Enter the host PIN once; it's remembered on that browser and sent only in a request header, never in a URL. Each phase has one main button that says what it does: "Open voting", "Close voting", then "Reveal results", which needs a second click because it can't be undone, plus "Reopen voting" while closed. Before voting closes it shows a QR code and the address for phones, and live counts (people waiting, ballots submitted, still scoring). After the reveal it shows the full scoreboard with exact totals, gold stars on each category's winner, and a CSV download. Keys: F full screen, T light/dark (light is the default, since projectors wash out dark themes).

## The contest folder

The contest is described by `entries.json` in `CONTEST_DIR`, next to the photos it names. `entries.schema.json` defines the format, so editors with a JSON language server autocomplete fields and flag mistakes. `sample/` is a complete example.

```json
{
  "title": "Holiday Bakeoff",
  "entries": [
    { "id": "cheesecake", "name": "Gingerbread Cheesecake", "photo": "cheesecake.jpg", "team": "Team Sugarplum" }
  ]
}
```

- `title` (optional): up to 100 characters. Defaults to "Holiday Bakeoff".
- `entries` (required): 2 to 12 bakes, in ballot order.
  - `id`: 1 to 32 lowercase letters, digits and dashes. Votes are stored by ID, so don't change it once voting has started.
  - `name`: the bake's name, shown on the ballot. Must be unique.
  - `photo`: a file name in the same folder (`.jpg`, `.jpeg`, `.png`, `.webp`, `.gif` or `.svg`, up to 15 MB).
  - `team`: who baked it. Voters don't see it until results are revealed.

`bakeoffctl check DIR` checks a folder against the server and `bakeoffctl upload DIR` installs it (see above). To check one locally without a server, `go run . -check DIR`. Either way, every problem is listed at once (entry numbers start at 0).

At startup, if `CONTEST_DIR` has no `entries.json`, the server logs a warning and runs the built-in sample contest, so a fresh deploy still works. If `entries.json` exists but has problems, the server refuses to start and logs every problem, so the wrong contest can never run by accident.

Keep the real contest folder out of git: the repo is public and `team` gives away who baked what.

## Scoring

Each voter scores every bake from 0 to 5 in three categories: Presentation, Taste and Christmas-y. A score is any decimal with up to 10 digits after the point, so `3.1415` is fine. A comma also works as the decimal point, since some phone keyboards only offer one. Signs, exponents and anything above 5 are rejected.

Scores are stored exactly as decimals (`04.50` is stored as `4.5`) and added up with exact fractions (`math/big.Rat`), never floating point, so totals are exact: `0.1 + 0.2` is `0.3`.

- A category's score for a bake is the sum of every counted ballot's score for it.
- A bake's overall score is the sum of its three category scores, equally weighted.
- Only complete, submitted ballots count.
- Equal scores tie. Tied bakes share the rank and are all winners.

## Contest phases

The host moves the contest through four phases. Every action must name the phase the host's screen is showing, so a double press or an out-of-date screen is rejected instead of skipping ahead.

```
not_open --open--> open --close--> closed --reveal--> revealed
                     ^               |
                     +----reopen-----+
```

- **Open:** voters score at their own pace. Every valid score is saved as it's typed, and an invalid one is rejected without touching the saved value. Submitting with missing scores is refused, with the missing ones listed in ballot order.
- **After submitting**, a voter can keep editing until voting closes. Changing a score keeps the ballot submitted. Clearing one makes it incomplete, so it goes back to unsubmitted.
- **Reopen** keeps every ballot as it was.
- **Reveal** tallies the submitted ballots once and fixes the results, along with a copy of the entries, so editing `entries.json` afterwards can't change them. A reveal can't be undone.

## Saved state

Everything lives in memory and is saved to `$DATA_DIR/state.json` within half a second of any change, and again on shutdown. The file is replaced atomically. It holds the phase, every device and ballot, and the revealed results. The contest itself comes from `entries.json` each time the server starts.

If the file can't be loaded (bad JSON, an unknown phase, an out-of-range score, a ballot pointing at a missing device), it's moved aside to `state.json.corrupt-<time>` and the server starts fresh, so the votes can still be recovered by hand.

Each ballot belongs to a device, and each device keeps a list of ballots. Ballots also record where they came from (`device`, or `paper` for host-entered ballots), so letting several people vote from one phone or entering paper ballots won't need a change to the saved format.

## API

Errors are JSON: `{"error": "..."}`. Requests that change state must send `Content-Type: application/json`. Browsers can't send that from another site without a CORS preflight, which the server never approves, so another site can't change someone's ballot.

Voter routes identify the voter by the device cookie (see below). Host routes need an `X-Host-Pin` header.

| Route | Who | Purpose |
|---|---|---|
| `GET /api/state` | voter | This device's snapshot: phase, entries (no teams), categories, its own ballot with the missing scores in ballot order, and after the reveal the results with teams. |
| `GET /api/events` | voter | Server-Sent Events: the same snapshot on connect, after every phase change, and after this device's ballot changes (also from another tab). Changes that arrive close together are merged into one update. A `ping` event every 15 s. |
| `PUT /api/scores` | voter | `{"entry", "category", "value"}`. `value` must be a string, so the exact digits arrive; `""` clears the score. Returns the saved value in standard form, whether the ballot is submitted, and what's still missing. 422 with `entry` and `category` if the value is invalid, 409 if voting isn't open. |
| `POST /api/submit` | voter | Submit this device's ballot. Returns the snapshot, or 422 with `missing` (in ballot order). |
| `GET /photos/{name}` | anyone | An entry's photo. Only photos named in `entries.json` are served, so the file itself (which has the teams) can't be fetched. |
| `POST /api/host/check` | host | Check the PIN (204 if correct). |
| `GET /api/host/state` | host | Host snapshot: phase, entries, counts (devices, submitted, still scoring), and after the reveal the full results. |
| `GET /api/host/events` | anyone | Server-Sent Events of the host snapshot. It holds nothing secret before the reveal, so it needs no PIN. `EventSource` can't send headers, and the PIN must never go in a URL. |
| `POST /api/host/step` | host | `{"action": "open"/"close"/"reopen"/"reveal", "from": <phase shown on screen>}`. 409 if the phase has moved on or the action isn't allowed now. |
| `GET /api/host/results.csv` | host | Scoreboard with exact totals, after the reveal. |
| `POST /api/host/reset` | host | `{"confirm": "reset"}`. Archives the state and starts a fresh contest (see Starting over). |
| `GET /api/host/contest` | host | The running contest with teams and photo sizes, and whether it's the built-in sample. |
| `PUT /api/host/contest` | host | Multipart form: an `entries` file (entries.json) and one `photo` file per photo. Checked in full first (422 with `problems`); then it replaces the contest folder and the running contest without a restart. 409 once voting has opened or anyone has scored. `?dry_run=1` only checks. |
| `GET /api/host/backup` | host | The saved state as a download. |
| `GET /qr.svg` | anyone | QR code of the voter page's address, using the scheme and host the request came in on. |

Before the reveal, no response or stream contains team names, totals or anyone else's scores. A test checks every voter and host route in every phase.

## Load test

`cmd/loadtest` runs a whole contest against a server with simulated voters. Each one has its own connections and cookie (like separate phones), keeps a live event stream open, and fills in all nine scores at its own pace once voting opens, with plenty of odd decimals (up to 10 places, some typed with a comma). One in eight tries an invalid score first and must get a 422 naming the box. Some drop their stream halfway through and reconnect, and must see every score they saved. One in five change a score after submitting, and a few fill everything in but never submit. The host side opens voting, waits for the ballots, closes, checks that a late score and a double-pressed button are refused, and reveals.

It then checks that the results count exactly the submitted ballots, that every total matches an independent exact sum of what the voters saved, that every phone got the same results with teams, and that the CSV agrees. It prints how long each phase change took to reach the voters, from the host's click, and exits non-zero on any error or if a change takes longer than `-limit` (default 2 s).

```sh
go run ./cmd/loadtest -url https://bakeoff.5.78.111.152.sslip.io -n 150 -pin-file ~/.config/bakeoff/host-pin -reset
```

The server holds a single contest, so the run needs it fresh: not opened yet and with no visitors. Without `-reset` it refuses to start on a used contest. `-reset` archives whatever is there and starts fresh before the run, and again afterwards, so the test ballots don't linger. Don't use it once real voting has begun.

Options: `-n` (voters, default 100), `-think` (voters finish within about this long, default 20s), `-ramp` (spread arrivals over this long, default 10s), `-drops` (voters who reconnect mid-ballot, default 10), `-unsubmitted` (default 5), `-seed`. On macOS, run `ulimit -n 4096` first for runs above about 200 voters.

## Starting over

`bakeoffctl reset`, or `POST /api/host/reset` with `{"confirm": "reset"}` and the host PIN, archives the whole state to `state.json.reset-<time>` next to `state.json` and starts a fresh contest. Open pages follow along. It's for clearing out a rehearsal or a load test, so the host page deliberately has no button for it:

```sh
curl -X POST -H "X-Host-Pin: $(cat ~/.config/bakeoff/host-pin)" -H 'Content-Type: application/json' \
  -d '{"confirm":"reset"}' https://bakeoff.5.78.111.152.sslip.io/api/host/reset
```

## Voters

There is no login. The first request from a browser gets an anonymous device ID in a cookie (`bakeoff_device`: 16 random bytes, HttpOnly, SameSite=Lax, one year, Secure when the request came over HTTPS). Later requests carry it back, so a voter who leaves and returns keeps their ballot. A missing or malformed cookie is replaced with a new ID. `GET /healthz` doesn't set a cookie.

## Deploy

Coolify on the Hetzner server builds the `Dockerfile` from `main` of the public GitHub repo and serves it behind its Caddy proxy (TLS through Let's Encrypt) at `https://bakeoff.5.78.111.152.sslip.io`. The container listens on port `8080`. It is the `bakeoff` application in Coolify's `bakeoff` project.

Production settings in Coolify, matching pulse-check:

- **Persistent storage** `bakeoff-data` mounted at `/data`, so state survives restarts and redeploys.
- **`HOST_PIN`** environment variable. The local copy is in `~/.config/bakeoff/host-pin`.
- **Consistent container name** turned on, so Coolify stops the old container before starting the new one. Without it, two copies would serve and write the state file at the same time during a deploy.
- **Auto deploy** turned off, so a push can't restart the app during the contest.
- **Force HTTPS** turned on. Plain HTTP redirects to HTTPS, so the device cookie is always `Secure`.

To deploy, use the Coolify UI or its API. The Coolify dashboard isn't exposed publicly, so tunnel to it first:

```sh
ssh -fN -L 18000:localhost:8000 hetzner
curl -X POST -H "Authorization: Bearer $(cat ~/.config/coolify/token)" \
  "http://localhost:18000/api/v1/deploy?uuid=sxgi8pyqtptwoswfeonq5irl"
```
