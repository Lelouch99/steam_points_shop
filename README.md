# Steam Points Shop Browser

A browser for Steam's Points Shop with real filters: Owned Games, Item Type,
maximum cost, search and sort. It only browses; you redeem on Steam.

## Run

    cp .env.example .env    (then fill it in)
    docker compose up -d --build

Open http://127.0.0.1:8080. The first catalogue copy takes about ten minutes
(two polite crawls of Steam at one request a second); after that it refreshes daily.

Without Docker: set the same variables in your shell and `go run ./cmd/steam_points_shop`.
`LISTEN_ADDR` (default `127.0.0.1:8080`) and `DATA_DIR` (default `./data`) can be set the same way.

Without a key the whole catalogue is still browsable, with real game names;
only the "Owned games" filter needs it. A catalogue file from an older build is
replaced by itself at start-up (about ten minutes, the old one is served meanwhile).

## Test

    go test ./...

## Licence

GNU Affero General Public License v3.0; see `LICENSE`. Steam Points Shop Browser is not affiliated with Valve.
