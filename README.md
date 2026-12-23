# Steam Points Shop Browser

An easier way to browse Steam's Points Shop. Find backgrounds, avatars, frames,
emoticons and more, and filter them by the games you own, by type and by cost.

**Try it: https://steampointshop.margrave-servers.com**

This is an independent fan project. It is not affiliated with, endorsed by or
sponsored by Valve or Steam.

## What you can do

- Browse everything in the Points Shop, grouped by game or as one long list.
- Show only items from games you own.
- Narrow down by kind of item, or by how many points it costs (including free ones).
- Search by item or game name, and sort by cost, name or newest.
- See what is new: items added since the last big Steam sale (Spring, Summer,
  Autumn or Winter) ended carry a
  "New" tag, and one switch shows only those.
- Find Steam's latest sale or event items first, at the top of the front page.
- Preview animated items before you decide.
- Tap any item to open it on Steam.

The site is only for browsing. You still get items on Steam itself; the site
cannot spend your points or see how many you have. It works on phones too.

New items can take up to a day to show up.

## Is it safe?

You don't need to sign in to browse. Signing in is only needed to show items
from the games you own.

- **Your Steam password stays with Steam.** You sign in on Steam's own page, the
  same way many other sites do. This site never sees your password and cannot
  do anything on your account.
- **It only learns two things about you:** which Steam account you are, and
  which games you own. Steam shares your games only if you have set them to
  public in your Steam privacy settings.
- **It forgets you.** Nothing about you is saved permanently. Your details are
  removed when you sign out, or after 30 days without a visit.
- **No ads and no tracking.**
- **Nothing is hidden.** The code is public here for anyone to check.

Like most websites, the site is delivered through a network provider
(Cloudflare), which can see visitors' internet addresses.

There is a short privacy page on the site: https://steampointshop.margrave-servers.com/privacy

Questions, or found a problem? Please open an issue on this page.

## For developers

The rest of this page is for people who want to run their own copy.

### Run your own

    cp .env.example .env    (then fill it in)
    docker compose up -d --build

Open http://127.0.0.1:8080. The first catalogue copy takes about ten minutes
(two polite crawls of Steam at one request a second); after that it refreshes daily.

Without Docker: set the same variables in your shell and `go run ./cmd/steam_points_shop`.
`LISTEN_ADDR` (default `127.0.0.1:8080`) and `DATA_DIR` (default `./data`) can be set the same way.

Without a key the whole catalogue is still browsable, with real game names;
only the "Owned games" filter needs it. A catalogue file from an older build is
replaced by itself at start-up (about ten minutes, the old one is served meanwhile).

### Test

    go test ./...

## Licence

GNU Affero General Public License v3.0; see `LICENSE`.
