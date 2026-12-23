// Package catalogue copies Steam's Points Shop catalogue into one SQLite file
// (Importer), answers queries over it (Store) and keeps it fresh (Refresher).
package catalogue

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"steam_points_shop/internal/steamapi"
)

//go:embed steam_apps.txt
var steamAppsFile string

// steamApps maps Steam's own app ids to a display name, which may be empty.
var steamApps = func() map[int64]string {
	apps := map[int64]string{}
	for _, line := range strings.Split(steamAppsFile, "\n") {
		id, name, _ := strings.Cut(strings.TrimSpace(line), " ")
		if n, err := strconv.ParseInt(id, 10, 64); err == nil {
			apps[n] = strings.TrimSpace(name)
		}
	}
	return apps
}()

// itemTypes maps Steam's community_item_class to an Item Type.
// 12 and 16 were confirmed against live data on 2026-12-22.
var itemTypes = map[int]string{
	3: "Background", 4: "Emoticon", 8: "Game Profile", 11: "Animated Sticker",
	12: "Chat Effect", 13: "Mini Profile", 14: "Avatar Frame", 15: "Animated Avatar",
	16: "Steam Deck Keyboard", 17: "Startup Movie",
}

const (
	rewardItem  = 1
	rewardBadge = 2 // Seasonal Badge; reward type 6, auto-generated bundles, is dropped
)

// Importer crawls Steam's catalogue endpoint into a new catalogue file.
type Importer struct {
	BaseURL       string                  // Steam's API; empty means the real one
	Key           string                  // Web API key, used only for Steam's full app list; may be empty
	Client        *http.Client            // nil means a default client
	Pace          time.Duration           // pause between requests; zero means one second
	Backoff       time.Duration           // first wait after a rate-limit answer; zero means 30 seconds
	FallbackNames func() map[int64]string // game names to use where Steam's full app list has none
}

type definition struct {
	AppID   int64   `json:"appid"`
	DefID   int64   `json:"defid"`
	Type    int     `json:"type"`
	Class   int     `json:"community_item_class"`
	Cost    int     `json:"point_cost,string"`
	Created int64   `json:"timestamp_created"`
	Updated int64   `json:"timestamp_updated"`
	End     int64   `json:"timestamp_available_end"`
	Bundle  []int64 `json:"bundle_defids"`
	Data    struct {
		Name        string `json:"item_name"`
		Title       string `json:"item_title"`
		Description string `json:"item_description"`
		Animated    bool   `json:"animated"`
		Small       string `json:"item_image_small"`
		Large       string `json:"item_image_large"`
		Webm        string `json:"item_movie_webm"`
		Mp4         string `json:"item_movie_mp4"`
		WebmSmall   string `json:"item_movie_webm_small"`
		Mp4Small    string `json:"item_movie_mp4_small"`
		Badges      []struct {
			Image string `json:"image"`
		} `json:"badge_data"`
	} `json:"community_item_data"`
}

// Import writes a complete catalogue file at path, or returns an error and leaves nothing there.
func (im *Importer) Import(ctx context.Context, path string) error {
	all, err := im.crawl(ctx, true)
	if err != nil {
		return err
	}
	direct, err := im.crawl(ctx, false)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	os.Remove(tmp)
	if err := write(tmp, all, direct, im.names(ctx, all)); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// crawl pages through the whole catalogue. Bundle-Only Items are returned only when asked for.
func (im *Importer) crawl(ctx context.Context, withBundleOnly bool) ([]definition, error) {
	q := url.Values{"count": {"1000"}, "language": {"english"}}
	if withBundleOnly {
		q.Set("include_direct_purchase_disabled", "true")
	}
	var defs []definition
	for {
		var page struct {
			Response struct {
				Total       int          `json:"total_count"`
				NextCursor  string       `json:"next_cursor"`
				Definitions []definition `json:"definitions"`
			} `json:"response"`
		}
		if err := im.get(ctx, "/ILoyaltyRewardsService/QueryRewardItems/v1/", q, &page); err != nil {
			return nil, err
		}
		r := page.Response
		defs = append(defs, r.Definitions...)
		if len(r.Definitions) == 0 || r.NextCursor == "" || r.NextCursor == q.Get("cursor") {
			// An empty page ends the crawl, so make sure it is the real end and not a hiccup.
			if len(defs) == 0 || len(defs)*100 < r.Total*95 {
				return nil, fmt.Errorf("catalogue crawl ended early: %d of %d definitions", len(defs), r.Total)
			}
			return defs, nil
		}
		q.Set("cursor", r.NextCursor)
		if err := sleep(ctx, cmp.Or(im.Pace, time.Second)); err != nil {
			return nil, err
		}
	}
}

// get retries rate-limit and server-error answers a few times, waiting longer each time.
func (im *Importer) get(ctx context.Context, path string, q url.Values, v any) error {
	for try := 1; ; try++ {
		err := steamapi.Get(ctx, im.Client, im.BaseURL, path, q, v)
		var se *steamapi.StatusError
		if !errors.As(err, &se) || (se.Code != http.StatusTooManyRequests && se.Code < 500) || try == 5 {
			return err
		}
		wait := cmp.Or(se.RetryAfter, cmp.Or(im.Backoff, 30*time.Second)*time.Duration(try))
		slog.Warn("Steam asked us to slow down; waiting", "status", se.Code, "wait", wait)
		if err := sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// appBatch is how many app ids go in one name request; Steam answered 300 and refused 500 on 2026-12-22.
const appBatch = 200

// names gathers a game name per app id: Steam's keyed app list, then the fallback, then our own list.
// Apps in defs that still have no name are looked up without a key.
func (im *Importer) names(ctx context.Context, defs []definition) map[int64]string {
	names := map[int64]string{}
	if im.Key != "" {
		q := url.Values{"key": {im.Key}, "max_results": {"50000"}, "include_games": {"true"}, "include_dlc": {"true"},
			"include_software": {"true"}, "include_videos": {"true"}, "include_hardware": {"true"}}
		for {
			var page struct {
				Response struct {
					Apps []struct {
						AppID int64  `json:"appid"`
						Name  string `json:"name"`
					} `json:"apps"`
					More bool  `json:"have_more_results"`
					Last int64 `json:"last_appid"`
				} `json:"response"`
			}
			if err := im.get(ctx, "/IStoreService/GetAppList/v1/", q, &page); err != nil {
				slog.Warn("game names: Steam's app list is unavailable, using fallbacks", "err", err)
				break
			}
			for _, a := range page.Response.Apps {
				names[a.AppID] = a.Name
			}
			if !page.Response.More || sleep(ctx, cmp.Or(im.Pace, time.Second)) != nil {
				break
			}
			q.Set("last_appid", strconv.FormatInt(page.Response.Last, 10))
		}
	}
	if im.FallbackNames != nil {
		for id, name := range im.FallbackNames() {
			if names[id] == "" {
				names[id] = name
			}
		}
	}
	for id, name := range steamApps {
		if name != "" {
			names[id] = name
		}
	}

	var missing []int64
	for _, d := range defs {
		if names[d.AppID] == "" {
			missing = append(missing, d.AppID)
		}
	}
	slices.Sort(missing)
	for batch := range slices.Chunk(slices.Compact(missing), appBatch) {
		q := url.Values{"language": {"english"}}
		for i, id := range batch {
			q.Set(fmt.Sprintf("appids[%d]", i), strconv.FormatInt(id, 10))
		}
		var page struct {
			Response struct {
				Apps []struct {
					AppID int64  `json:"appid"`
					Name  string `json:"name"`
				} `json:"apps"`
			} `json:"response"`
		}
		if err := im.get(ctx, "/ICommunityService/GetApps/v1/", q, &page); err != nil {
			slog.Warn("game names: Steam's name lookup is unavailable, some games stay unnamed", "err", err)
			break
		}
		for _, a := range page.Response.Apps {
			names[a.AppID] = a.Name
		}
		if sleep(ctx, cmp.Or(im.Pace, time.Second)) != nil {
			break
		}
	}
	return names
}

const schema = `
CREATE TABLE items(
  defid INTEGER PRIMARY KEY, appid INTEGER NOT NULL, game TEXT NOT NULL, type TEXT NOT NULL,
  cost INTEGER NOT NULL, title TEXT NOT NULL, description TEXT NOT NULL, animated INTEGER NOT NULL,
  image TEXT NOT NULL, image_small TEXT NOT NULL, webm TEXT NOT NULL, mp4 TEXT NOT NULL,
  created INTEGER NOT NULL, updated INTEGER NOT NULL, ends INTEGER NOT NULL,
  bundle_only INTEGER NOT NULL, steam INTEGER NOT NULL);
CREATE TABLE members(bundle INTEGER NOT NULL, pos INTEGER NOT NULL, member INTEGER NOT NULL, PRIMARY KEY(bundle, pos)) WITHOUT ROWID;
-- an Item is listed under its own Item Type and under each of its members' types
CREATE TABLE item_types(type TEXT NOT NULL, defid INTEGER NOT NULL, PRIMARY KEY(type, defid)) WITHOUT ROWID;
CREATE TABLE meta(k TEXT PRIMARY KEY, v INTEGER NOT NULL) WITHOUT ROWID;
CREATE VIRTUAL TABLE fts USING fts5(title, game, content='items', content_rowid='defid', prefix='2 3');`

const finish = `
INSERT INTO item_types SELECT type, defid FROM items
  UNION SELECT i.type, m.bundle FROM members m JOIN items i ON i.defid = m.member;
INSERT INTO fts(fts) VALUES('rebuild');
CREATE INDEX items_app ON items(appid, cost);
CREATE INDEX items_cost ON items(cost, defid);
CREATE INDEX items_game ON items(game COLLATE NOCASE, appid);
INSERT INTO meta SELECT 'items', COUNT(*) FROM items;`

func write(path string, all, direct []definition, names map[int64]string) (err error) {
	db, err := openDB(path, "rwc")
	if err != nil {
		return err
	}
	defer func() {
		if cerr := db.Close(); err == nil {
			err = cerr
		}
	}()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(schema); err != nil {
		return err
	}
	redeemable := map[int64]bool{}
	for _, d := range direct {
		redeemable[d.DefID] = true
	}
	unknown := map[int]bool{}
	for _, d := range all {
		if d.Type != rewardItem && d.Type != rewardBadge {
			continue
		}
		typ, image := itemTypes[d.Class], cmp.Or(d.Data.Large, d.Data.Small)
		_, steam := steamApps[d.AppID]
		if d.Type == rewardBadge {
			typ, steam = "Seasonal Badge", true
			if len(d.Data.Badges) > 0 {
				image = d.Data.Badges[0].Image
			}
		} else if typ == "" {
			typ = "Other"
			if !unknown[d.Class] {
				unknown[d.Class] = true
				slog.Warn("unknown community item class stored as Other", "class", d.Class, "example", d.DefID)
			}
		}
		_, err := tx.Exec(`INSERT OR REPLACE INTO items VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			d.DefID, d.AppID, cmp.Or(strings.TrimSpace(names[d.AppID]), fmt.Sprintf("App %d", d.AppID)), typ, d.Cost,
			cmp.Or(d.Data.Title, d.Data.Name), d.Data.Description, d.Data.Animated, image, d.Data.Small,
			cmp.Or(d.Data.WebmSmall, d.Data.Webm), cmp.Or(d.Data.Mp4Small, d.Data.Mp4),
			d.Created, d.Updated, d.End, !redeemable[d.DefID], steam)
		if err != nil {
			return err
		}
		for pos, member := range d.Bundle {
			if _, err := tx.Exec(`INSERT OR REPLACE INTO members VALUES(?,?,?)`, d.DefID, pos, member); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(finish); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO meta VALUES('updated', ?)`, time.Now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
