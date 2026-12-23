package catalogue

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	SectionPage = 20 // game sections returned at a time
	ItemPage    = 60 // Items returned at a time in a flat list
)

// Query is the filter shape from the page address, plus who is asking.
type Query struct {
	Text    string   // search words, matched against Item title and game name
	Types   []string // Item Types to keep; empty keeps all
	MaxCost int      // zero means no limit
	Free    bool     // only Items that cost nothing; MaxCost is then ignored
	Steam   bool     // include Steam-Issued Items
	Sort    string   // "costd" (default), "cost", "title", "titled", "new" or "newd"
	Games   string   // ByGame: order of the sections: "name" (default), "count" or "new", each with a "d" for descending

	NewOnly  bool  // only New Items
	NewSince int64 // unix time the last Steam Sale ended; Items added after it are New. Zero: none are

	OwnedOnly bool    // limit Game-Linked Items to Owned
	Owned     []int64 // Owned Game ids
	OwnedKey  string  // changes whenever Owned changes; lets the Store keep per-Item-Type counts

	ByGame  bool  // sections per game, instead of one flat list
	Feature bool  // ByGame, in the default order and without search text: lead with the latest Featured Event
	RowLen  int   // ByGame: Items per section; zero means all of them
	App     int64 // only this game
	Offset  int   // sections (ByGame) or Items to skip
}

type Item struct {
	DefID, AppID int64
	Game, Type   string
	Title        string
	Cost         int
	Animated     bool
	Image        string // still, from Steam's large slot
	ImageSmall   string // Steam's small slot; for some Item Types this is the animated file
	Webm         string
	Ends         int64 // unix time the Item stops being available; zero means never
	Steam        bool
	Created      int64  // unix time Steam added the Item
	New          bool   // a New Item, by the Query's NewSince
	Members      []Item // what a Game Profile contains
}

type Section struct {
	AppID int64
	Game  string
	Total int
	Items []Item
}

type Result struct {
	Sections   []Section // when Query.ByGame
	Items      []Item    // otherwise
	More       bool      // there is another page after this one
	TotalItems int
	TotalGames int
	TypeCounts map[string]int // per Item Type, applying every filter except Types

	// What an empty result could offer instead. Set only when TotalItems is zero.
	InOtherGames int // matches in games that are not Owned Games
	SteamIssued  int // matches among Steam-Issued Items, when they are switched off
}

// Store answers queries over one catalogue file, which it never writes to.
type Store struct {
	Updated time.Time
	Items   int // every stored Item, Bundle-Only ones included

	db       *sql.DB
	path     string
	featured int64 // the latest Featured Event's app; zero if the catalogue has none

	mu     sync.Mutex
	counts map[string]map[string]int
}

// Featured is the latest Featured Event's app; zero if the catalogue has none.
func (s *Store) Featured() int64 { return s.featured }

func Open(path string) (*Store, error) {
	db, err := openDB(path, "ro")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4) // each open query sorts in memory, so a crowd waits its turn instead of using it all up
	s := &Store{db: db, path: path, counts: map[string]map[string]int{}}
	var updated int64
	err = db.QueryRow(`SELECT (SELECT v FROM meta WHERE k='updated'), (SELECT v FROM meta WHERE k='items')`).Scan(&updated, &s.Items)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("catalogue file %s is unusable: %w", filepath.Base(path), err)
	}
	s.Updated = time.Unix(updated, 0)
	// A Featured Event is one of Steam's apps with a Game Profile. The latest is the one that arrived
	// last, by its first Item: an old event that gains an Item later does not come back.
	err = db.QueryRow(`SELECT appid FROM items WHERE steam=1 GROUP BY appid HAVING SUM(type='Game Profile')>0
		ORDER BY MIN(created) DESC, appid DESC LIMIT 1`).Scan(&s.featured)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		db.Close()
		return nil, fmt.Errorf("catalogue file %s is unusable: %w", filepath.Base(path), err)
	}
	return s, nil
}

// openDB opens a catalogue file read-only ("ro") or for creation ("rwc"). Temporary
// data stays in memory: in the container only the data folder is writable.
func openDB(path, mode string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	abs = filepath.ToSlash(abs)
	if !strings.HasPrefix(abs, "/") {
		abs = "/" + abs // Windows drive path
	}
	return sql.Open("sqlite", (&url.URL{Scheme: "file", Path: abs, RawQuery: "mode=" + mode + "&_pragma=temp_store(2)"}).String())
}

func (s *Store) Close() error { return s.db.Close() }

const itemCols = `defid, appid, game, type, cost, title, animated, image, image_small, webm, ends, steam, created`

// fields are the scan targets for itemCols, in the same order.
func (it *Item) fields() []any {
	return []any{&it.DefID, &it.AppID, &it.Game, &it.Type, &it.Cost, &it.Title, &it.Animated,
		&it.Image, &it.ImageSmall, &it.Webm, &it.Ends, &it.Steam, &it.Created}
}

var orders = map[string]string{
	"costd":  "cost DESC, title='', title COLLATE NOCASE, defid",
	"cost":   "cost, title='', title COLLATE NOCASE, defid",
	"title":  "title='', title COLLATE NOCASE, defid",
	"titled": "title='', title COLLATE NOCASE DESC, defid",
	"new":    "created, defid", // when Steam added the Item
	"newd":   "created DESC, defid DESC",
}

// byName is the A to Z order of games; leading punctuation does not count.
const (
	gameName = `ltrim(game, ' !"#$%&''()*+,-./:;<=>?@[\]^_{|}~') COLLATE NOCASE`
	byName   = gameName + `, appid`
)

// gameOrders are the orders of game sections; "count" is by how many Items match.
var gameOrders = map[string]string{
	"name":   byName,
	"named":  gameName + ` DESC, appid`,
	"count":  `COUNT(*), ` + byName,
	"countd": `COUNT(*) DESC, ` + byName,
	"new":    `MAX(created), ` + byName, // by each game's newest matching Item
	"newd":   `MAX(created) DESC, ` + byName,
}

type scope int

const (
	asAsked   scope = iota
	anyGame         // ignore "Only games I own"
	steamOnly       // Steam-Issued Items only
)

// where builds the filter. Everything the user typed goes in as a parameter.
func (q Query) where(sc scope, withTypes bool) (string, []any) {
	conds, args := []string{"bundle_only=0"}, []any{}
	gameLinked := "steam=0"
	if q.OwnedOnly && sc != anyGame {
		ids := make([]string, len(q.Owned))
		for i, id := range q.Owned {
			ids[i] = strconv.FormatInt(id, 10)
		}
		// a plain list of integers measured faster than a temporary table
		gameLinked += " AND appid IN (" + strings.Join(ids, ",") + ")"
	}
	switch {
	case sc == steamOnly:
		conds = append(conds, "steam=1")
	case q.Steam:
		conds = append(conds, "(steam=1 OR ("+gameLinked+"))")
	default:
		conds = append(conds, gameLinked)
	}
	if q.Free {
		conds = append(conds, "cost=0")
	} else if q.MaxCost > 0 {
		conds, args = append(conds, "cost<=?"), append(args, q.MaxCost)
	}
	if withTypes && len(q.Types) > 0 {
		conds = append(conds, "defid IN (SELECT defid FROM item_types WHERE type IN (?"+strings.Repeat(",?", len(q.Types)-1)+"))")
		for _, t := range q.Types {
			args = append(args, t)
		}
	}
	if m := match(q.Text); m != "" {
		conds, args = append(conds, "defid IN (SELECT rowid FROM fts WHERE fts MATCH ?)"), append(args, m)
	}
	if q.App != 0 {
		conds, args = append(conds, "appid=?"), append(args, q.App)
	}
	if q.NewOnly {
		conds, args = append(conds, "created>?"), append(args, q.newSince())
	}
	return strings.Join(conds, " AND "), args
}

// newSince is NewSince as a query value: before any Steam Sale has ended, later than any Item.
func (q Query) newSince() int64 {
	if q.NewSince == 0 {
		return math.MaxInt64
	}
	return q.NewSince
}

// match turns the user's text into a full-text query: every word must match, as a
// prefix. Only letters and digits survive, so nothing the user types is query syntax.
func match(text string) string {
	if utf8.RuneCountInString(strings.TrimSpace(text)) < 2 {
		return ""
	}
	words := strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	words = words[:min(len(words), 8)]
	var terms []string
	for _, w := range words {
		if utf8.RuneCountInString(w) >= 2 { // a lone letter is slow as a prefix and, mid-typing, would match nothing as a word
			term := `"` + w + `"*`
			if end := len(w) - 1; utf8.RuneCountInString(w) >= 3 && strings.ContainsAny(w[end:], "sStT") {
				// the apostrophe may be left out: "Baldur's" is indexed as "baldur s", "Don't" as "don t"
				term = `(` + term + ` OR "` + w[:end] + ` ` + w[end:] + `")`
			}
			terms = append(terms, term)
		}
	}
	return strings.Join(terms, " AND ")
}

func (s *Store) Search(ctx context.Context, q Query) (Result, error) {
	var res Result
	where, args := q.where(asAsked, true)
	order := cmp.Or(orders[q.Sort], orders["costd"])
	count := func(sc scope, dst ...any) error {
		w, a := q.where(sc, true)
		return s.db.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(DISTINCT appid) FROM items WHERE `+w, a...).Scan(dst...)
	}
	if err := count(asAsked, &res.TotalItems, &res.TotalGames); err != nil {
		return res, err
	}

	if q.ByGame {
		games := cmp.Or(gameOrders[q.Games], byName)
		sections, sectionArgs := games, slices.Clone(args)
		if m := match(q.Text); m != "" {
			// games whose name starts with the text, then names that contain it (apostrophes aside), then
			// games whose name matches, then matches by Item title only
			sections = `instr(lower(game), lower(?)) = 1 DESC,
				instr(replace(replace(lower(game), '''', ''), '’', ''), replace(replace(lower(?), '''', ''), '’', '')) > 0 DESC,
				defid IN (SELECT rowid FROM fts WHERE fts MATCH ?) DESC, ` + games
			text := strings.TrimSpace(q.Text)
			sectionArgs = append(sectionArgs, text, text, "{game} : ("+m+")")
		}
		// The Featured Event leads the first page and is left out of its usual place on every page.
		feature := q.Feature && s.featured != 0 && q.App == 0 && strings.TrimSpace(q.Text) == "" && games == byName
		others := where
		if feature {
			others += " AND appid<>" + strconv.FormatInt(s.featured, 10)
			if q.Offset == 0 {
				var sec Section
				err := s.db.QueryRowContext(ctx, `SELECT appid, game, COUNT(*) FROM items WHERE `+where+` AND appid=? GROUP BY appid`,
					append(slices.Clone(args), s.featured)...).Scan(&sec.AppID, &sec.Game, &sec.Total)
				if err == nil {
					res.Sections = append(res.Sections, sec)
				} else if !errors.Is(err, sql.ErrNoRows) { // no rows: none of its Items match the filters
					return res, err
				}
			}
		}
		lead := len(res.Sections)
		rows, err := s.db.QueryContext(ctx, `SELECT appid, game, COUNT(*) FROM items WHERE `+others+
			` GROUP BY appid ORDER BY `+sections+` LIMIT ? OFFSET ?`, append(sectionArgs, SectionPage+1, q.Offset)...)
		if err != nil {
			return res, err
		}
		for rows.Next() {
			var sec Section
			if err := rows.Scan(&sec.AppID, &sec.Game, &sec.Total); err != nil {
				rows.Close()
				return res, err
			}
			res.Sections = append(res.Sections, sec)
		}
		if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
			return res, err
		}
		if res.More = len(res.Sections) > lead+SectionPage; res.More {
			res.Sections = res.Sections[:lead+SectionPage]
		}
		limit := -1 // SQLite: no limit
		if q.RowLen > 0 {
			limit = q.RowLen
		}
		for i := range res.Sections {
			res.Sections[i].Items, err = s.items(ctx, `SELECT `+itemCols+` FROM items WHERE `+where+` AND appid=? ORDER BY `+order+` LIMIT ?`,
				append(args, res.Sections[i].AppID, limit)...)
			if err != nil {
				return res, err
			}
		}
	} else {
		var err error
		res.Items, err = s.items(ctx, `SELECT `+itemCols+` FROM items WHERE `+where+` ORDER BY `+order+` LIMIT ? OFFSET ?`,
			append(args, ItemPage+1, q.Offset)...)
		if err != nil {
			return res, err
		}
		if res.More = len(res.Items) > ItemPage; res.More {
			res.Items = res.Items[:ItemPage]
		}
	}
	mark := func(items []Item) {
		for i := range items {
			items[i].New = items[i].Created > q.newSince()
		}
	}
	mark(res.Items)
	for _, sec := range res.Sections {
		mark(sec.Items)
	}
	if err := s.addMembers(ctx, &res); err != nil {
		return res, err
	}

	var err error
	if res.TypeCounts, err = s.typeCounts(ctx, q); err != nil {
		return res, err
	}
	if res.TotalItems == 0 {
		var games int
		if q.OwnedOnly {
			if err := count(anyGame, &res.InOtherGames, &games); err != nil {
				return res, err
			}
		}
		if !q.Steam {
			if err := count(steamOnly, &res.SteamIssued, &games); err != nil {
				return res, err
			}
		}
	}
	return res, nil
}

func (s *Store) items(ctx context.Context, query string, args ...any) ([]Item, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []Item
	for rows.Next() {
		var it Item
		if err := rows.Scan(it.fields()...); err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// addMembers fills in what each Game Profile in the result contains.
func (s *Store) addMembers(ctx context.Context, res *Result) error {
	profiles := map[int64]*Item{}
	var ids []string
	note := func(items []Item) {
		for i := range items {
			if items[i].Type == "Game Profile" {
				profiles[items[i].DefID] = &items[i]
				ids = append(ids, strconv.FormatInt(items[i].DefID, 10))
			}
		}
	}
	note(res.Items)
	for _, sec := range res.Sections {
		note(sec.Items)
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT bundle, `+itemCols+` FROM members JOIN items ON defid = member
		WHERE bundle IN (`+strings.Join(ids, ",")+`) ORDER BY bundle, pos`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var bundle int64
		var it Item
		if err := rows.Scan(append([]any{&bundle}, it.fields()...)...); err != nil {
			return err
		}
		profiles[bundle].Members = append(profiles[bundle].Members, it)
	}
	return rows.Err()
}

// typeCounts counts matches per Item Type, ignoring the Item Type filter itself.
// Without search text the answer depends on few inputs, so it is kept for as long
// as this catalogue file and the account's library (OwnedKey) last.
func (s *Store) typeCounts(ctx context.Context, q Query) (map[string]int, error) {
	q.App = 0 // the sidebar describes the whole view, not one game's section
	key := ""
	if match(q.Text) == "" {
		key = fmt.Sprint(q.OwnedOnly, "|", q.MaxCost, "|", q.Free, "|", q.Steam)
		if q.NewOnly {
			key += fmt.Sprint("|new", q.NewSince)
		}
		if q.OwnedOnly {
			key += "|" + q.OwnedKey
		}
		s.mu.Lock()
		cached, ok := s.counts[key]
		s.mu.Unlock()
		if ok {
			return cached, nil
		}
	}
	where, args := q.where(asAsked, false)
	rows, err := s.db.QueryContext(ctx, `SELECT type, COUNT(*) FROM item_types WHERE defid IN (SELECT defid FROM items WHERE `+where+`) GROUP BY type`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var typ string
		var n int
		if err := rows.Scan(&typ, &n); err != nil {
			return nil, err
		}
		counts[typ] = n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if key != "" {
		s.mu.Lock()
		if len(s.counts) > 200 { // shortcut: crude bound, fine for one account; use an LRU if many accounts ever share a Store
			clear(s.counts)
		}
		s.counts[key] = counts
		s.mu.Unlock()
	}
	return counts, nil
}
