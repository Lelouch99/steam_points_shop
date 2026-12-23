// Package web serves the page: HTTP handlers, templates and static files.
package web

import (
	"cmp"
	"context"
	"embed"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"steam_points_shop/internal/catalogue"
	"steam_points_shop/internal/steamuser"
)

// Identity answers which Steam account a request is for, if any.
type Identity interface {
	Account(r *http.Request) (steamID string, ok bool)
}

// Library answers which games an account owns.
type Library interface {
	Owned(ctx context.Context, steamID string) (steamuser.Games, error)
	Refresh(ctx context.Context, steamID string) (steamuser.Games, error)
}

type Server struct {
	Store    func() *catalogue.Store // the current catalogue; nil until the first import finishes
	Identity Identity
	Library  Library

	SignIn  *steamuser.SignIn // the public version, where it is the Identity too; nil in the private one
	Contact string            // how to reach the operator, for the public version's privacy page

	Now func() time.Time // the clock; nil means time.Now
}

//go:embed static page.html public.html
var files embed.FS

var tmpl = template.Must(template.ParseFS(files, "page.html", "public.html"))

const (
	// This path serves every file name in the catalogue, including the newer ones with
	// sub-folders (20/movie_small/x.webm) that the older steamcommunity/public path does not.
	cdn    = "https://shared.fastly.steamstatic.com/community_assets/images/items/"
	rowLen = 12 // Items sent per game section; the page shows as many as fit one row
	csp    = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; form-action 'self'; " +
		"img-src 'self' https://shared.fastly.steamstatic.com; media-src https://shared.fastly.steamstatic.com; base-uri 'none'; frame-ancestors 'none'"
	signInImages = "https://community.akamai.steamstatic.com" // Valve's sign-in button, on the public version only
)

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.page)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.message(w, http.StatusNotFound, "Page not found", "There is nothing at this address.")
	})
	mux.HandleFunc("POST /refresh-games", s.refreshGames)
	mux.Handle("GET /static/", http.FileServerFS(files))
	protection := http.NewCrossOriginProtection() // no other site may trigger "refresh my games" or a sign-out
	policy := csp
	if s.SignIn != nil {
		protection.AddTrustedOrigin(s.SignIn.Origin()) // for older browsers behind a tunnel that changes Host; NewSignIn checked the address
		policy = strings.Replace(csp, "img-src 'self'", "img-src 'self' "+signInImages, 1)
		mux.HandleFunc("GET /auth/login", s.SignIn.Start)
		mux.HandleFunc("GET /auth/callback", s.signedIn)
		mux.HandleFunc("POST /auth/logout", s.signOut)
		mux.HandleFunc("GET /privacy", s.privacy)
	}
	guarded := protection.Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", policy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		if s.SignIn != nil {
			h.Set("Vary", "Cookie")
			if _, ok := s.SignIn.Account(r); ok || strings.HasPrefix(r.URL.Path, "/auth/") {
				h.Set("Cache-Control", "private, no-store")
			}
			if s.SignIn.HTTPS() {
				// The tunnel says how the visitor reached it. A forged header only earns a redirect to our own address.
				if r.Header.Get("X-Forwarded-Proto") == "http" {
					http.Redirect(w, r, s.SignIn.Origin()+r.URL.RequestURI(), http.StatusPermanentRedirect)
					return
				}
				h.Set("Strict-Transport-Security", "max-age=31536000")
			}
		}
		guarded.ServeHTTP(w, r)
	})
}

var (
	allTypes = []string{"Game Profile", "Animated Avatar", "Avatar Frame", "Mini Profile", "Animated Sticker", "Background", "Emoticon", "Startup Movie",
		"Chat Effect", "Steam Deck Keyboard", "Seasonal Badge", "Other"}
	wideTypes = []string{"Background", "Mini Profile", "Startup Movie"} // 16:9 art gets a double-width tile
	maxCosts  = []int{500, 1000, 2000, 5000}
)

// view is everything the page address carries.
type view struct {
	Q        string
	Types    []string
	Max      int
	Free     bool   // only Items that cost nothing
	Steam    bool   // Steam-Issued Items are included; on unless switched off
	New      bool   // only New Items
	Feat     bool   // the latest Featured Event leads the games; on unless switched off
	Sort     string // Items by: cost, title, new (when Steam added them)
	Desc     bool
	GSort    string // game sections by: name, count, new (each game's newest Item)
	GDesc    bool
	Show     string // game, all
	AllGames bool   // "Owned games" is off
	App      int64  // one game's section, opened; 0 for every game
}

// desc reads a direction, falling back to the usual one for what is sorted.
func desc(q url.Values, key string, usual bool) bool {
	switch q.Get(key) {
	case "asc":
		return false
	case "desc":
		return true
	}
	return usual
}

// on reads a switch that is on unless switched off. An unticked checkbox sends
// nothing, so the form says it was the form with "f".
func on(q url.Values, key string) bool {
	return q.Get(key) != "0" && (!q.Has("f") || q.Has(key))
}

// gamesHighFirst says whether the game order usually reads highest first: Item count and date do, names do not.
func (v view) gamesHighFirst() bool { return v.GSort != "name" }

// parse reads a view from an address, falling back to the default for any unusable value.
func parse(q url.Values) view {
	v := view{Q: strings.TrimSpace(q.Get("q")), Sort: "cost", GSort: "name", Show: "game"}
	v.Steam, v.Feat = on(q, "steam"), on(q, "feat")
	v.Free = q.Get("max") == "free"
	v.New = q.Get("new") == "1"
	if r := []rune(v.Q); len(r) > 100 {
		v.Q = string(r[:100])
	}
	asked := strings.Split(strings.Join(q["type"], ","), ",") // the address uses commas, the form repeats the field
	for _, t := range allTypes {
		if slices.Contains(asked, t) {
			v.Types = append(v.Types, t)
		}
	}
	if m, _ := strconv.Atoi(q.Get("max")); slices.Contains(maxCosts, m) {
		v.Max = m
	}
	if s := q.Get("sort"); s == "title" || s == "new" {
		v.Sort = s
	}
	if s := q.Get("gsort"); s == "count" || s == "new" {
		v.GSort = s
	}
	// cost, date and Item count usually read highest first, names A to Z
	v.Desc, v.GDesc = desc(q, "dir", v.Sort != "title"), desc(q, "gdir", v.gamesHighFirst())
	if q.Get("show") == "all" {
		v.Show = "all"
	} else {
		v.App, _ = strconv.ParseInt(q.Get("app"), 10, 64)
	}
	v.AllGames = q.Get("games") == "all" || (q.Has("f") && !q.Has("owned"))
	return v
}

// URL is the canonical address of the view, with extra key-value pairs added.
func (v view) URL(extra ...string) string {
	q := url.Values{}
	if v.Q != "" {
		q.Set("q", v.Q)
	}
	if len(v.Types) > 0 {
		q.Set("type", strings.Join(v.Types, ","))
	}
	if v.Free {
		q.Set("max", "free")
	} else if v.Max > 0 {
		q.Set("max", strconv.Itoa(v.Max))
	}
	if !v.Steam {
		q.Set("steam", "0")
	}
	if v.New {
		q.Set("new", "1")
	}
	if !v.Feat {
		q.Set("feat", "0")
	}
	dir := map[bool]string{false: "asc", true: "desc"}
	if v.Sort != "cost" {
		q.Set("sort", v.Sort)
	}
	if v.Desc != (v.Sort != "title") {
		q.Set("dir", dir[v.Desc])
	}
	if v.GSort != "name" {
		q.Set("gsort", v.GSort)
	}
	if v.GDesc != v.gamesHighFirst() {
		q.Set("gdir", dir[v.GDesc])
	}
	if v.Show != "game" {
		q.Set("show", v.Show)
	}
	if v.AllGames {
		q.Set("games", "all")
	}
	if v.App != 0 {
		q.Set("app", strconv.FormatInt(v.App, 10))
	}
	for i := 0; i+1 < len(extra); i += 2 {
		q.Set(extra[i], extra[i+1])
	}
	if len(q) == 0 {
		return "/"
	}
	return "/?" + q.Encode()
}

// SearchText is the text searched for: a single letter searches nothing yet.
func (v view) SearchText() string {
	if utf8.RuneCountInString(v.Q) < 2 {
		return ""
	}
	return v.Q
}

// featOff says what keeps the Featured Event from leading this view, or nothing when it can; the Store applies the same rule.
func (v view) featOff() string {
	switch {
	case !v.Steam:
		return "Needs Steam Items"
	case v.SearchText() != "":
		return "Not in search"
	case v.Show != "game":
		return "Games view only"
	case v.GSort != "name" || v.GDesc:
		return "Only by Name, A to Z"
	}
	return ""
}

func (v view) filters() int {
	n := len(v.Types)
	if v.Max > 0 || v.Free {
		n++
	}
	if !v.Steam { // hiding Steam-Issued Items narrows the results
		n++
	}
	if v.New {
		n++
	}
	return n
}

type pageData struct {
	V          view
	Public     bool   // visitors identify themselves with Sign in through Steam
	HasProfile bool   // there is an account, so "refresh my games" makes sense
	CanOwn     bool   // and Steam returned games for it, so "Owned games" works
	OwnedOn    bool   // the Owned Games filter is applied to this page
	FeatOff    string // why the "Featured" switch cannot change this page; empty when it can
	Note       string // why "Owned games" is disabled
	Types      []typeRow
	MaxCosts   []option
	Sorters    []sorter
	Count      string // how many Items match, for the phone sheet's button
	NFilters   int
	Changed    bool // anything differs from the default page, so "Reset" is offered
	Status     string
	LastSale   string // New means added since this Steam Sale ended; empty before any has

	NoCatalogue bool
	Total       int
	InOther     string // empty-state offers, already worded
	SteamIssued string
	NoSuchGame  bool // one game's page, and neither a search nor a filter is why it is empty
	AllGamesURL string
	SteamURL    string

	more
	Updated string
}

// more is one page of results: what "load more" appends.
type more struct {
	ByGame   bool
	Sections []section
	Cards    []card
	MoreURL  string
}

type typeRow struct {
	ID      int
	Name    string
	Count   int
	Checked bool
}

func (t typeRow) Shown() string { return commas(t.Count) }

type option struct {
	Value, Label string
	Selected     bool
}

// sorter is one sort control: what to sort by, and a link that turns the order round.
type sorter struct {
	Name, Of, Aria string // field name, what it orders, and the list's full name for a screen reader
	Labelled       bool   // Of is also shown beside it
	Options        []option
	DirName, Dir   string // the direction's field; Dir is set only when it is not the usual one
	Desc           bool
	FlipURL        string
}

type section struct {
	AppID     int64
	Game      string
	Total     string
	N         int
	InLibrary bool
	Featured  bool // the Featured Event, leading the page
	Open      bool
	Span      int    // tiles wide, 1 to 6, when the section is small enough to share a row; else 0
	ToggleURL string // plain link
	ToggleHX  string // the same change as a fragment
	Cards     []card
}

type card struct {
	ID        int64
	Title     string
	Game      string // shown only in the flat list
	Type      string
	Cost      string
	Label     string // the whole card, for a screen reader
	Ends      string
	New       bool // a New Item
	Wide, Emo bool
	LeadTitle string // the piece pictured: the Item, or the member matching the Item Type filter
	Still     string
	Anim      string // animated image, fetched only on request
	Webm      string // movie, fetched only on request
	Inside    string // the Item Types a Game Profile contains
	Strip     []thumb
}

type thumb struct{ Src, Title string }

func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	ctx, params := r.Context(), r.URL.Query()
	v := parse(params)
	hx := r.Header.Get("HX-Request") == "true"
	everyGame := v
	everyGame.App = 0
	withSteam := everyGame
	withSteam.Steam = true
	oneSection := hx && v.App != 0 && r.Header.Get("HX-Target") != "wrap" // "All N" and "Fewer" replace only their own section
	searched := v
	searched.Q = v.SearchText()
	p := pageData{V: v, Public: s.SignIn != nil, NFilters: v.filters(), Changed: searched.URL() != "/", FeatOff: v.featOff(),
		AllGamesURL: everyGame.URL("games", "all"), SteamURL: withSteam.URL()}
	p.ByGame = v.Show == "game"

	var games steamuser.Games
	if id, ok := s.Identity.Account(r); !ok {
		p.Note = "To use this, set STEAM_API_KEY and STEAM_PROFILE (see the README), then restart."
		if p.Public {
			p.Note = "Sign in through Steam to filter by the games you own."
		}
	} else {
		p.HasProfile = true
		var err error
		if games, err = s.Library.Owned(ctx, id); err != nil {
			slog.Warn("could not fetch Owned Games", "err", err)
			p.Note = "Steam could not be reached for your games. Try “Refresh games” shortly."
		} else if len(games.IDs) == 0 {
			p.Note = "Steam returned no games for this account. If you own games, set Game details to Public: in Steam, open your profile, then Edit Profile, Privacy Settings, Game details."
		} else {
			p.CanOwn = true
		}
	}
	p.OwnedOn = p.CanOwn && !v.AllGames
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	var newSince int64 // Items Steam added after the last Steam Sale ended are New
	if sale, ok := catalogue.LastSteamSale(now()); ok {
		newSince, p.LastSale = sale.End.Unix(), sale.Name
	}

	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Add("Vary", "HX-Request, HX-Target")
	if h.Get("Cache-Control") == "" { // a session has set it already
		h.Set("Cache-Control", "no-cache")
	}
	if p.CanOwn {
		h.Set("Cache-Control", "private, no-store") // filtered or labelled by one person's Owned Games
	}
	if hx && !oneSection && !params.Has("offset") { // "All N" and "load more" are not new views
		h.Set("HX-Push-Url", v.URL())
	}

	st := s.Store()
	if st == nil {
		p.NoCatalogue, p.Status = true, "No catalogue yet"
		p.types(v, nil)
		s.render(w, "page", p)
		return
	}
	offset, _ := strconv.Atoi(params.Get("offset"))
	offset = max(offset, 0)
	folded := params.Has("fold")
	d := map[bool]string{true: "d"}
	q := catalogue.Query{Text: searched.Q, Types: v.Types, MaxCost: v.Max, Free: v.Free, Steam: v.Steam,
		Sort: v.Sort + d[v.Desc], Games: v.GSort + d[v.GDesc], NewOnly: v.New, NewSince: newSince, Feature: v.Feat,
		OwnedOnly: p.OwnedOn, Owned: games.IDs, OwnedKey: games.Key(), ByGame: p.ByGame, Offset: offset}
	if p.ByGame {
		q.App = v.App
		if v.App == 0 || folded {
			q.RowLen = rowLen
		}
	}
	res, err := st.Search(ctx, q)
	if err != nil {
		slog.Error("catalogue query failed", "err", err)
		s.message(w, http.StatusInternalServerError, "The catalogue could not be read", "Wait a moment, then try again.")
		return
	}

	for _, it := range res.Items {
		p.Cards = append(p.Cards, newCard(it, v, true))
	}
	for _, sec := range res.Sections {
		sv := section{AppID: sec.AppID, Game: sec.Game, N: sec.Total, Total: plural(sec.Total, "Item"),
			InLibrary: !p.OwnedOn && slices.Contains(games.IDs, sec.AppID), Open: q.RowLen == 0,
			Featured: v.Feat && p.FeatOff == "" && sec.AppID == st.Featured()}
		id := strconv.FormatInt(sec.AppID, 10)
		if sv.Open {
			sv.ToggleURL, sv.ToggleHX = everyGame.URL()+"#g"+id, v.URL("app", id, "fold", "1")
		} else {
			sv.ToggleURL = v.URL("app", id)
			sv.ToggleHX = sv.ToggleURL
		}
		tiles := 0
		for _, it := range sec.Items {
			c := newCard(it, v, false)
			sv.Cards = append(sv.Cards, c)
			tiles++
			if c.Wide {
				tiles++
			}
		}
		if len(sec.Items) == sec.Total && tiles <= 6 {
			sv.Span = tiles
		}
		p.Sections = append(p.Sections, sv)
	}
	if res.More {
		step := catalogue.ItemPage
		if p.ByGame {
			step = catalogue.SectionPage
		}
		p.MoreURL = v.URL("offset", strconv.Itoa(offset+step))
	}
	switch {
	case oneSection:
		s.render(w, "sections", p.more)
		return
	case hx && offset > 0:
		s.render(w, "more", p.more)
		return
	}

	p.Total = res.TotalItems
	p.Status = plural(res.TotalItems, "Item")
	p.Count = commas(res.TotalItems)
	if p.ByGame && res.TotalItems > 0 {
		p.Status += " in " + plural(res.TotalGames, "game")
	}
	if n := res.InOtherGames; n == 1 {
		p.InOther = "1 in other games."
	} else if n > 1 {
		p.InOther = commas(n) + " in other games."
	}
	if n := res.SteamIssued; n > 0 {
		p.SteamIssued = commas(n) + " in Steam Items."
	}
	p.NoSuchGame = v.App != 0 && searched.Q == "" && p.NFilters == 0
	p.types(v, res.TypeCounts)
	p.Updated = st.Updated.Format("2 January 2006")
	s.render(w, "page", p)
}

// types fills in the sidebar's form options.
func (p *pageData) types(v view, counts map[string]int) {
	for i, t := range allTypes {
		checked := slices.Contains(v.Types, t)
		if t != "Other" || counts[t] > 0 || checked { // rows without a match stay, so the controls below keep their place
			p.Types = append(p.Types, typeRow{i, t, counts[t], checked})
		}
	}
	p.MaxCosts = []option{{"0", "Any", v.Max == 0 && !v.Free}, {"free", "Free", v.Free}}
	for _, m := range maxCosts {
		p.MaxCosts = append(p.MaxCosts, option{strconv.Itoa(m), "Up to " + commas(m), v.Max == m && !v.Free})
	}
	dir := map[bool]string{false: "asc", true: "desc"}
	items := sorter{Name: "sort", Of: "Items", Aria: "Sort Items by", DirName: "dir", Desc: v.Desc, FlipURL: v.URL("dir", dir[!v.Desc]),
		Options: []option{{"cost", "Cost", v.Sort == "cost"}, {"title", "Name", v.Sort == "title"}, {"new", "Date", v.Sort == "new"}}}
	if v.Desc != (v.Sort != "title") {
		items.Dir = dir[v.Desc]
	}
	if v.Show == "game" { // two controls, so each says what it orders
		items.Labelled = true
		games := sorter{Name: "gsort", Of: "Games", Labelled: true, Aria: "Sort games by", DirName: "gdir", Desc: v.GDesc, FlipURL: v.URL("gdir", dir[!v.GDesc]),
			Options: []option{{"name", "Name", v.GSort == "name"}, {"count", "Items", v.GSort == "count"}, {"new", "Date", v.GSort == "new"}}}
		if v.GDesc != v.gamesHighFirst() {
			games.Dir = dir[v.GDesc]
		}
		p.Sorters = append(p.Sorters, games)
	}
	p.Sorters = append(p.Sorters, items)
}

func (s *Server) render(w http.ResponseWriter, name string, data any) {
	if err := tmpl.ExecuteTemplate(w, name, data); err != nil {
		slog.Error("page template failed", "err", err)
	}
}

// message answers with a page that says one thing and links back to the opening page.
func (s *Server) message(w http.ResponseWriter, code int, title, text string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	s.render(w, "message", struct{ Title, Text string }{title, text})
}

func newCard(it catalogue.Item, v view, showGame bool) card {
	it.Title = cmp.Or(it.Title, "Unnamed "+it.Type) // Steam has no name for some Items
	c := card{ID: it.DefID, Title: it.Title, Type: it.Type, Cost: commas(it.Cost) + " pts", New: it.New}
	if it.Cost == 0 {
		c.Cost = "Free"
	}
	if showGame {
		c.Game = it.Game
	}
	if it.Ends > 0 {
		c.Ends = time.Unix(it.Ends, 0).UTC().Format("2 January 2006")
	}
	lead := it // under an Item Type filter a Game Profile leads with the matching member
	var inside []string
	for _, m := range it.Members {
		if lead.DefID == it.DefID && slices.Contains(v.Types, m.Type) {
			lead = m
		}
		if !slices.Contains(inside, m.Type) {
			inside = append(inside, m.Type)
		}
		c.Strip = append(c.Strip, thumb{asset(m, cmp.Or(m.Image, m.ImageSmall)), m.Type + ": " + m.Title})
	}
	c.Inside = strings.Join(inside, ", ")
	c.LeadTitle = lead.Title
	c.Wide = slices.Contains(wideTypes, lead.Type)
	c.Emo = lead.Type == "Emoticon"
	c.Still = asset(lead, cmp.Or(lead.Image, lead.ImageSmall))
	switch {
	case lead.Webm != "":
		c.Webm = asset(lead, lead.Webm)
	case lead.Animated && lead.Image != "" && lead.ImageSmall != "" && lead.ImageSmall != lead.Image:
		c.Anim = asset(lead, lead.ImageSmall) // Steam keeps the animated file in the small slot
	}
	c.Label = it.Title + ", " + it.Game + ", " + it.Type
	if c.New {
		c.Label += ", new"
	}
	if c.Inside != "" {
		c.Label += ", includes " + c.Inside
	}
	c.Label += ", " + c.Cost
	if c.Ends != "" {
		c.Label += ", ends " + c.Ends
	}
	c.Label += ". Opens in Steam."
	return c
}

func asset(it catalogue.Item, file string) string {
	if file == "" {
		return ""
	}
	return cdn + strconv.FormatInt(it.AppID, 10) + "/" + file
}

// refreshGames fetches the account's Owned Games again, then returns to the page it came from.
func (s *Server) refreshGames(w http.ResponseWriter, r *http.Request) {
	if id, ok := s.Identity.Account(r); ok && (s.SignIn == nil || s.SignIn.MayRefresh(id)) {
		if _, err := s.Library.Refresh(r.Context(), id); err != nil {
			slog.Warn("refresh my games failed", "err", err)
		}
	}
	back := "/"
	if ref, err := url.Parse(r.Referer()); err == nil {
		back = parse(ref.Query()).URL() // only ever one of our own addresses
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// signedIn receives the visitor back from Steam's sign-in page.
func (s *Server) signedIn(w http.ResponseWriter, r *http.Request) {
	err := s.SignIn.Finish(w, r)
	if err == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	slog.Warn("a sign-in did not work", "err", err)
	code, text := http.StatusBadRequest, "Nothing has changed. You can go back and try again."
	if errors.Is(err, steamuser.ErrBusy) {
		code, text = http.StatusTooManyRequests, "Many people are signing in right now. Wait a moment, then try again."
	}
	s.message(w, code, "Sign-in did not work", text)
}

func (s *Server) signOut(w http.ResponseWriter, r *http.Request) {
	s.SignIn.Stop(w, r)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) privacy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	s.render(w, "privacy", s.Contact)
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return commas(n) + " " + noun + "s"
}

// commas writes 12345 as "12,345".
func commas(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
