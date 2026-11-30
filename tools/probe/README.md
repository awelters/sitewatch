# Human-run Planet capability probe

**You run this, locally, in your own terminal. Do not run it from an AI-agent session, and never paste the credentials file, a token, the config with secrets, or raw output into an AI conversation, issue or screenshot.** It is mock-tested by `scripts\check.ps1`; real entitlements are only established by running it yourself against your own account.

## What it does

[planet_probe.py](planet_probe.py) (Python standard library only) performs at most four HTTPS requests with no retries (`--list-dates` mode: one token request plus at most twelve search pages; `--render-dates` mode: one token request plus two Processing requests per date, at most four dates):

1. Client-credentials token request to the configured authorization host (`https://services.sentinel-hub.com/auth/realms/main/protocol/openid-connect/token`, per [Planet authentication](https://docs.planet.com/develop/authentication/)).
2. Catalog search (`/catalog/v1/search`) of one configured Sandbox collection over a tiny bounding box and a historical interval.
3. One true-color Processing render (`/process/v1`) of at most 256x256 pixels for the first returned date.

Safeguards: credentials come from a JSON file (never a command-line argument or shell history); the file and the output directory must be outside this repository; only the two official hosts are allowed, HTTPS only, redirects are refused, TLS is verified; error bodies are discarded and never printed; tokens and secrets are wrapped so they cannot appear in `repr`/log text. The report distinguishes authentication, catalog search and render success, and reports quota/entitlement/no-data/timeout categories. It does **not** query credits, trial expiry, or the Statistical API, and it cannot check render georeferencing; those report `unknown`/`no`.

## Run it

1. Create a credentials file **outside this repository** containing exactly:
   ```json
   {"client_id": "<your OAuth client id>", "client_secret": "<your OAuth client secret>"}
   ```
   Restrict it to your user (macOS/Linux: `chmod 600`). The OAuth client is created under *OAuth Clients* in your Planet account.
2. Copy [probe-config.example.json](probe-config.example.json) somewhere outside the repository and edit it. It has no secrets. Check the bounding box against the [official Sandbox GeoJSON](https://docs.planet.com/data/imagery/planetscope/sandbox/) and confirm the collection's data deployment via `deployment_host` (EU `services.sentinel-hub.com`, confirmed working for the Sandbox PlanetScope collection on 2026-11-25; or US `services-uswest2.sentinel-hub.com`). **Leave `auth_host` as `services.sentinel-hub.com`**: it is the documented token server, and pointing it at the US host returned HTTP 503. The default evalscript assumes `red`/`green`/`blue` band names for `analytic_8b_sr_udm2`; that evalscript produced a PNG on 2026-11-25, but the image content should be checked by eye (see `--render-dates` below).
3. Validate settings without any network call:
   ```sh
   python tools/probe/planet_probe.py --config /path/to/probe.json --dry-run
   ```
4. Run it (PowerShell: `$env:SITEWATCH_PLANET_CREDENTIALS_FILE = 'C:\path\creds.json'`; bash: `export ...`):
   ```sh
   python tools/probe/planet_probe.py --config /path/to/probe.json --credentials /path/to/creds.json
   ```
   Exit code 0 = every stage succeeded, 1 = a categorized capability failure, 2 = could not start (bad settings).

The output is a sanitized capability table (authentication, search and render results, with no secrets). You may share that table; share nothing else. Credential handling is described in [docs/live-demo.md](../../docs/live-demo.md).

## Choosing demo dates: `--list-dates`

The normal run only looks at one page of 10 search results, which come back newest first, so its two "usable dates" can be days apart. To pick a proper before/after pair, list every acquisition date instead:

1. In your external config, set `interval_from` / `interval_to` to the span you want to browse (the whole Sandbox range is `2022-05-01T00:00:00Z` to `2023-04-30T23:59:59Z`). Use a small `bbox` over your chosen sandbox region.
2. Run:
   ```sh
   python tools/probe/planet_probe.py --config /path/to/probe.json --credentials /path/to/creds.json --list-dates
   ```
   Optional: `--min-separation-days 60` (default) and `--max-cloud 20` (default, percent).

It makes one token request plus at most 12 search pages of up to 100 scenes (13 requests total, no render, no image saved). Results come back **newest first**, so a truncated listing is missing the *oldest* dates. It prints the same kind of sanitized table plus the number of scenes, the scene property names (names only, no values), one row per acquisition date, and up to three suggested pairs. Each scene's returned footprint is tested against your box: a date only counts as usable when a footprint contains all four corners of the box, and dates where none does are left out of the table (the number omitted is printed), because a render for them would be partly or fully blank. Suggested pairs use only usable dates, are at least `--min-separation-days` apart, closest to about four months, and differ from each other by at least two weeks. If more than 12 pages are needed, or a full page arrives without a next-page token, `Listing complete` says so; narrow the interval (for example one or two months at a time) and run again. Never trust a listing whose `Listing complete` is not `yes`.

Treat the suggestions as a starting list. Cloud values describe the whole scene, not the small area; comparing dates from the same season avoids mistaking seasonal change for site change; and you should view the rendered images before choosing. Whether this collection reports `eo:cloud_cover` at all is unverified until you run it (the table reports `Dates with cloud-cover metadata`). Dates, counts and cloud percentages are safe to share.

## Checking that candidate dates are good: `--render-dates`

The date listing only proves scenes exist. Once you have a candidate pair, render those dates and measure them:

1. Set `output_dir` in your external config to a folder **outside the repository** (the probe refuses a folder inside it).
2. Run (1 to 4 dates, `YYYY-MM-DD`; it makes 1 token request + 2 requests per date). **Use dates that `--list-dates` printed for your area.** A date with no scene over your box returns a blank (black) image, and the Catalog search matches scenes that merely touch the box, so even a listed date can cover only part of it. Dates that appear in `fixtures/planet/` are synthetic and are not real acquisitions:
   ```sh
   python tools/probe/planet_probe.py --config /path/to/probe.json --credentials /path/to/creds.json --render-dates <date-from-list-1>,<date-from-list-2>
   ```
3. Open the saved `probe-render-<date>.png` files from `output_dir` and look at them: blank areas, haze, stripes, an obviously different view between the two dates.

The printed table has one row per date:

| Column | Meaning |
| --- | --- |
| Blank % | Share of pixels that are black or fully transparent in the true-colour render. Over 50% is flagged as mostly blank (a mostly white render, over 50% near-white, is flagged separately). |
| Valid data % | Share of pixels the provider marks as containing data (the `dataMask` band). Under 100% means part of your area has no data that day. |
| Cloud-flagged % of valid | Share of valid pixels flagged by the UDM2 `cloud` band. **It can read 0 on a visibly hazy image** (observed 2026-11-25), so never treat 0 as "clear". |
| Contrast | Brightness standard deviation divided by mean. Below 0.08 is flagged as possible haze, fog or thin cloud. Calibrated on only four renders: clear fields 0.48, a dim but usable image 0.16, a featureless hazy image 0.04, thick cloud 0.00. A rough aid, not a measurement. |
| Notes | Failures per date, size mismatches, or a cloud band whose values are not a clean 0/1 flag. |

Limits to keep in mind:

- It measures the UDM2 **`cloud`** band only. The probe does not read shadow, haze or snow bands, whose names are not confirmed. The `cloud` band name comes from the Processing documentation's PlanetScope example; if your collection rejects it, the row says "quality mask unavailable" and the true-colour result still shows.
- Percentages are taken on the small render (at most 256 x 256 pixels), and several scenes on one date are mosaicked by the service.
- It does **not** verify georeferencing; request-side bounds only. Look at the images, or compare a recognisable feature against a map.
- The saved images are CC-BY-NC Sandbox data. Do not copy them into the repository without a notice and a check of the terms in [docs/notes.md](../../docs/notes.md).
- Blank and mask percentages are safe to share; the images stay on your machine unless you decide otherwise.

## Tests

Request construction, redaction, redirect refusal, host allow-list, request cap and every failure category are tested against a local loopback fake server (no Planet contact):

```sh
python -m unittest discover -s tools/probe -p "test_*.py"
```
