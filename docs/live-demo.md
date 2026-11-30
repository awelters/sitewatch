# Live demo with real Planet Sandbox imagery

Compose never runs live mode, so credentials cannot reach a container. The database runs in Compose; the API, worker and web app run directly on your machine. You need Go (or the Python venv), Node, a container engine and your own Planet credentials. The synthetic demo ([development.md](development.md)) is the fallback when a trial expires or the network is unavailable.

## Credential boundary

- Keep credentials in a JSON file **outside the repository**: `{"client_id": "...", "client_secret": "..."}`. Only its path goes into configuration (`SITEWATCH_PLANET_CREDENTIALS_FILE`). It is read once at start-up.
- Never paste a secret, token, authorization header or raw token response into an AI conversation, issue, screenshot, test, log or container. An ignored file is still readable by any tool with filesystem access under your account.
- OAuth client-credentials authentication sends the secret over HTTPS to the provider's authorization server, so it cannot literally stay on the laptop during authentication.
- A successful token only proves authentication. It does not prove access to every product, region or date.
- Before a first run, `tools/probe` ([README](../tools/probe/README.md)) is a small standard-library script that checks your account's access with a few requests and prints a sanitized table. Run it yourself in a separate terminal.

## Steps (Windows `cmd`, Go backend)

**1. Database**, from the repository root:

```bat
cd <path-to-repo>
docker compose up -d --wait db
docker compose run --rm migrate up
```

**2. API**, in its own terminal:

```bat
cd <path-to-repo>\services\api-go
set SITEWATCH_PLANET_MODE=live
set SITEWATCH_PLANET_CREDENTIALS_FILE=%USERPROFILE%\.sitewatch-secrets\planet.json
set SITEWATCH_ARTIFACT_DIR=..\..\runtime-data\artifacts
go run ./cmd/api
```

**3. Worker**, in another terminal, with the same three `set` lines (and the same artifact directory so the API can serve what the worker writes), then `go run ./cmd/worker`.

**4. Web app**, in a third terminal, then open <http://127.0.0.1:5173> (the dev server proxies `/api` to port 8000):

```bat
cd <path-to-repo>\apps\web
set VITE_SITEWATCH_DATA_MODE=planet_sandbox
npm run dev
```

In `cmd`, write `set NAME=value` with no quotes and no spaces around `=`; each terminal needs its own. In PowerShell use `$env:NAME='value'`. For the Python backend run `python -m sitewatch api` and `python -m sitewatch worker` from `services/api-python` with the venv. `VITE_SITEWATCH_DATA_MODE=live` is not a valid value; anything unrecognized is shown as the synthetic demo.

**5. Create the site.** The Planet Sandbox PlanetScope collection (`byoc-28eef896-9632-4546-a99e-cea34d74b21e`) is served by the API host `services.sentinel-hub.com` and has imagery over a small area of northern Idaho. On **Create site**, choose **Bounding box**:

| West | South | East | North |
| --- | --- | --- | --- |
| -116.545 | 46.575 | -116.535 | 46.585 |

or **Paste GeoJSON**:

```json
{
  "type": "Polygon",
  "coordinates": [
    [
      [-116.545, 46.575],
      [-116.535, 46.575],
      [-116.535, 46.585],
      [-116.545, 46.585],
      [-116.545, 46.575]
    ]
  ]
}
```

That is a box of about 800 m by 1.1 km.

**6. Compare.** Search `2022-05-01` to `2022-10-31`, pick `2022-05-10` as **before** and `2022-09-27` as **after**, and start the comparison.

**Stop:** Ctrl+C in each terminal, then `docker compose stop db`. Data stays in the `db-data` volume.

## What you see

<img src="media/planet-sandbox/live-comparison-2022-05-10-to-2022-09-27.png" alt="Comparison page from a live run: two 256 px Planet Sandbox renders, an Esri satellite map with the site outlined, provenance and a recorded review" width="420">

*Contains Planet Sandbox Data, (c) Planet Labs PBC, licensed [CC BY-NC 4.0](https://creativecommons.org/licenses/by-nc/4.0/). Modified: true-colour rendering, resampled to 256 px, shown in a screenshot. Basemap: Tiles © Esri. See the [notice](media/planet-sandbox/NOTICE.md).*

- The banner reads "Data mode: Planet Sandbox sample data" and each result carries a matching badge.
- Two 256 x 256 px true-colour renders side by side. For this pair the May image is partly cloud-covered and the September image is clear. A visual difference is not evidence of what changed; much of it is seasonal.
- The map shows the site on an Esri satellite basemap (on by default outside the synthetic demo; a checkbox turns it off). The Planet renders are not draped over the map; the map outlines where their bounds fall.
- Provenance with the CC BY-NC 4.0 attribution and the source scene ids. Cloud cover is **Unknown** because the Sandbox collection reports none.
- A review form. Reviews are append-only and survive a reload.

## Limits

- Render georeferencing is unverified against a known feature (the renders match the requested box by construction).
- A search covers at most 10 pages of 100 scenes and is rejected beyond that; keep the date range narrow.
- Sandbox imagery is CC BY-NC 4.0. Do not commit rendered images or screenshots without a notice and a check of the terms ([notes.md](notes.md)). Files the worker writes go to `runtime-data/`, which Git ignores.
- The live adapters have otherwise been tested only against mock servers.
