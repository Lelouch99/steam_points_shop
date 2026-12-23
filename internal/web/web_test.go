package web_test

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"steam_points_shop/internal/catalogue"
	"steam_points_shop/internal/steamtest"
	"steam_points_shop/internal/steamuser"
	"steam_points_shop/internal/web"
)

// The catalogue under test is built by the Importer from recorded Steam pages:
// Team Fortress 2 (35 Items), Hades (28), Counter-Strike 2 (28), and Steam's own
// sale, badge, chat and Steam Deck Items. The fake account owns the first two.

type fakeIdentity string

func (id fakeIdentity) Account(*http.Request) (string, bool) { return string(id), id != "" }

type fakeLibrary struct {
	games     []int64
	refreshes int
}

func (l *fakeLibrary) Owned(context.Context, string) (steamuser.Games, error) {
	return steamuser.Games{IDs: l.games}, nil
}
func (l *fakeLibrary) Refresh(ctx context.Context, id string) (steamuser.Games, error) {
	l.refreshes++
	return l.Owned(ctx, id)
}

type site struct {
	http.Handler
	lib *fakeLibrary
	now *time.Time // what the server takes the time to be
}

// during the Winter Sale 2026: the last Steam Sale to have ended is the Autumn Sale, on 8 October
var midWinterSale = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

func newSite(t *testing.T, account string, owned ...int64) site {
	t.Helper()
	return siteOf(t, steamtest.New(t), account, owned...)
}

// siteOf serves the catalogue this fake Steam returns.
func siteOf(t *testing.T, fake *steamtest.Fake, account string, owned ...int64) site {
	t.Helper()
	path := filepath.Join(t.TempDir(), "catalogue.db")
	im := &catalogue.Importer{BaseURL: fake.URL, Key: steamtest.Key, Pace: time.Microsecond}
	if err := im.Import(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	store, err := catalogue.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	lib := &fakeLibrary{games: owned}
	now := midWinterSale
	srv := &web.Server{Store: func() *catalogue.Store { return store }, Identity: fakeIdentity(account), Library: lib,
		Now: func() time.Time { return now }}
	return site{srv.Handler(), lib, &now}
}

func mySite(t *testing.T) site { return newSite(t, "76561198000000001", 440, 1145360) }

func (s site) do(method, target string, header ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func (s site) get(t *testing.T, target string) string {
	t.Helper()
	rec := s.do("GET", target)
	if rec.Code != 200 {
		t.Fatalf("GET %s: HTTP %d", target, rec.Code)
	}
	return rec.Body.String()
}

func all(body, pattern string) (out []string) {
	for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(body, -1) {
		out = append(out, html.UnescapeString(m[1]))
	}
	return
}

func cards(body string) []string { return all(body, `<a class="t"[^>]*>([^<]*)</a>`) }
func headings(body string) []string {
	return all(body, `<section[^>]*>\s*<header><div class="name"><h2[^>]*>([^<]*)</h2>`)
}
func status(body string) string { return all(body, `<p class="dim small">([^<]*)</p>`)[0] }
func count(body, itemType string) string {
	got := all(body, `<span>`+itemType+`</span><span class="dim small">(\d+)</span>`)
	if len(got) != 1 {
		return "not listed"
	}
	return got[0]
}

func has(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("page should contain %q", w)
		}
	}
}

func lacks(t *testing.T, body string, unwanted ...string) {
	t.Helper()
	for _, u := range unwanted {
		if strings.Contains(body, u) {
			t.Errorf("page should not contain %q", u)
		}
	}
}

func equal(t *testing.T, got, want any) {
	t.Helper()
	if g, ok := got.([]string); ok {
		if !slices.Equal(g, want.([]string)) {
			t.Errorf("got %q, want %q", got, want)
		}
	} else if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestOpensOnOwnedGamesGroupedByGameMostExpensiveFirst(t *testing.T) {
	body := mySite(t).get(t, "/")
	// the latest Featured Event first, then A to Z
	equal(t, headings(body), []string{"Steam Winter Sale 2026", "Hades", "Steam Deck", "Summer Collection - 2024", "Team Fortress 2", "Winter Collection - 2026", "Winter Sale Event 2019"})
	equal(t, status(body), "90 Items in 7 games")
	equal(t, cards(body)[12], "Hades Profile") // 10,000 pts, after the Featured Event's row of 12
	has(t, body, "All 28", "All 35", "Catalogue updated "+time.Now().Format("2 January 2006"), "not affiliated with Valve")
	lacks(t, body, "Counter-Strike", ">Reset</a>", ">Owned</span>")
}

func TestOwnedGamesPagesAreMarkedPrivate(t *testing.T) {
	s := mySite(t)
	if cc := s.do("GET", "/").Header().Get("Cache-Control"); !strings.Contains(cc, "private") {
		t.Errorf("Owned Games page: Cache-Control %q", cc)
	}
	// the whole-shop page still labels games "Owned", so it is personal too
	if cc := s.do("GET", "/?games=all").Header().Get("Cache-Control"); !strings.Contains(cc, "private") {
		t.Errorf("whole-shop page for an account: Cache-Control %q", cc)
	}
}

func TestTurningOffOnlyGamesIOwnShowsTheWholeShop(t *testing.T) {
	body := mySite(t).get(t, "/?games=all&steam=0")
	equal(t, headings(body), []string{"Counter-Strike 2", "Hades", "Team Fortress 2"})
	equal(t, status(body), "91 Items in 3 games")
	if n := strings.Count(body, ">Owned</span>"); n != 2 {
		t.Errorf("%d games marked as in the library, want 2", n)
	}
}

func TestSteamIssuedItemsShowUnlessSwitchedOff(t *testing.T) {
	body := mySite(t).get(t, "/")
	has(t, body, "Steam Winter Sale 2026", "Winter Collection - 2026", "Steam Deck")
	lacks(t, body, "Counter-Strike") // "Owned games" still governs Game-Linked Items
	equal(t, count(body, "Seasonal Badge"), "2")
	off := mySite(t).get(t, "/?steam=0")
	equal(t, count(off, "Seasonal Badge"), "0") // stays listed, so the switches below keep their place
	equal(t, count(off, "Other"), "not listed")
	equal(t, status(off), "63 Items in 2 games")
	lacks(t, off, "Steam Deck</h2>")
}

func TestItemTypeFilterFindsGameProfilesThroughTheirMembers(t *testing.T) {
	body := mySite(t).get(t, "/?type=Mini+Profile&steam=0")
	equal(t, cards(body), []string{"Hades Profile", "Hades"}) // the Bundle-Only "Hades Mini-Profile" is not listed alone
	equal(t, status(body), "2 Items in 1 game")
	// the Game Profile leads with its Mini Profile, and says what else it holds
	has(t, body, `alt="Hades Mini-Profile"`, `title="Mini Profile: Hades Mini-Profile"`,
		`href="https://store.steampowered.com/points/shop/reward/121167"`,
		`aria-label="Hades Profile, Hades, Game Profile, includes Background, Mini Profile, Avatar Frame, Animated Avatar, 10,000 pts. Opens in Steam."`)
}

func TestSeveralItemTypesAndTheirCounts(t *testing.T) {
	body := mySite(t).get(t, "/?type=Emoticon,Startup+Movie&steam=0")
	equal(t, status(body), "19 Items in 2 games")
	// counts ignore the Item Type filter itself, and count a Game Profile under what it contains
	for typ, want := range map[string]string{"Emoticon": "18", "Startup Movie": "1", "Background": "15", "Game Profile": "1", "Avatar Frame": "1", "Animated Avatar": "1"} {
		equal(t, count(body, typ), want)
	}
	has(t, body, `value="Emoticon" checked`, `value="Startup Movie" checked`)
	// other filters do change the counts
	equal(t, count(mySite(t).get(t, "/?max=500&steam=0"), "Game Profile"), "0")
}

func TestMaximumCost(t *testing.T) {
	body := mySite(t).get(t, "/?max=500&show=all&steam=0")
	equal(t, status(body), "32 Items") // 14 Backgrounds at 500 and 18 Emoticons at 100
	has(t, body, `<span class="cost">500 pts</span>`)
	lacks(t, body, `<span class="cost">1,000 pts</span>`)
}

func TestFreeShowsOnlyItemsThatCostNothing(t *testing.T) {
	// nothing listed in the recorded catalogue is free; the card's wording is checked in types_test.go
	body := mySite(t).get(t, "/?max=free&games=all&show=all")
	equal(t, status(body), "0 Items")
	has(t, body, `<option value="free" selected>Free</option>`, "Filters (1)", `id="reset" href="/"`)
}

func TestSearchMatchesGameAndItemNames(t *testing.T) {
	s := mySite(t)
	equal(t, status(s.get(t, "/?q=zag")), "10 Items in 1 game")
	equal(t, cards(s.get(t, "/?q=team+sent&sort=title")), []string{":sentry:", "Engineer (Sentry)"})
	equal(t, status(s.get(t, `/?q=%22+OR+*+(`)), "0 Items")
}

func TestSortAndFlatList(t *testing.T) {
	s := mySite(t)
	byCost := cards(s.get(t, "/?sort=cost&dir=asc&show=all&steam=0"))
	if !strings.HasPrefix(byCost[0], ":") { // Emoticons cost least, and their names start with a colon
		t.Errorf("cheapest first: got %q", byCost[0])
	}
	equal(t, cards(s.get(t, "/?sort=title&q=hades&type=Animated+Sticker"))[:2], []string{"Aphrodite", "Cerb"})
	equal(t, cards(s.get(t, "/?sort=title&dir=desc&q=team+sent")), []string{"Engineer (Sentry)", ":sentry:"})
	newest, oldest := cards(s.get(t, "/?sort=new&show=all")), cards(s.get(t, "/?sort=new&dir=asc&show=all"))
	equal(t, newest[0], "Winter Collection - 2026") // newest first unless turned round
	equal(t, oldest[0], "Gold Confetti")            // from the 2019 sale
	has(t, s.get(t, "/?sort=new"), `<option value="new" selected>Date</option>`, `href="/?dir=asc&amp;sort=new"`)
	flat := s.get(t, "/?show=all&steam=0")
	equal(t, headings(flat), []string(nil))
	equal(t, status(flat), "63 Items")
	has(t, flat, `<span class="g dim small">Team Fortress 2</span>`) // each card names its game
}

func TestFlatListComesSixtyAtATime(t *testing.T) {
	s := mySite(t)
	first := s.get(t, "/?show=all&steam=0")
	if n := len(cards(first)); n != 60 {
		t.Fatalf("%d cards on the first page, want 60", n)
	}
	has(t, first, `hx-get="/?offset=60&amp;show=all&amp;steam=0"`)
	rest := s.do("GET", "/?offset=60&show=all&steam=0", "HX-Request", "true").Body.String()
	if n := len(cards(rest)); n != 3 {
		t.Errorf("%d cards on the second page, want the last 3", n)
	}
	lacks(t, rest, "<html", "hx-trigger=\"revealed\"")
	// loading more is not a new view, so it must not add a history entry
	equal(t, s.do("GET", "/?offset=60&show=all", "HX-Request", "true").Header().Get("HX-Push-Url"), "")
}

func TestShowAllAndShowFewerForOneGame(t *testing.T) {
	s := mySite(t)
	folded := s.get(t, "/?steam=0")
	if n := len(cards(folded)); n != 24 {
		t.Errorf("%d cards, want one row of 12 for each of 2 games", n)
	}
	open := s.do("GET", "/?app=440", "HX-Request", "true").Body.String()
	if n := len(cards(open)); n != 35 {
		t.Errorf("All returned %d cards, want 35", n)
	}
	has(t, open, `<section class="sec" id="g440"`, `Fewer<span class="sr"> in Team Fortress 2</span></a>`, `href="/#g440"`) // back to the game's heading
	lacks(t, open, "<html", "Hades")
	again := s.do("GET", "/?app=440&fold=1", "HX-Request", "true").Body.String()
	if n := len(cards(again)); n != 12 {
		t.Errorf("Fewer returned %d cards, want 12", n)
	}
	// without scripts the same link is a whole page
	has(t, s.get(t, "/?app=440"), "<html", "35 Items in 1 game", "Fewer")
}

func TestSortingOnOneGamesPageStaysInThatGame(t *testing.T) {
	s := mySite(t)
	body := s.get(t, "/?app=440&type=Emoticon")
	has(t, body, `href="/?app=440&amp;gdir=desc&amp;type=Emoticon"`, `hx-get="/?app=440&amp;dir=asc&amp;type=Emoticon"`, `href="/?type=Emoticon#g440"`) // "Fewer" goes back to every game
	// an arrow or a sort list asks for the whole results area, unlike "All N"
	rec := s.do("GET", "/?app=440&f=1&owned=1&steam=1&feat=1&sort=title", "HX-Request", "true", "HX-Target", "wrap")
	has(t, rec.Body.String(), `id="wrap"`, "35 Items in 1 game", `<option value="title" selected>`)
	equal(t, rec.Header().Get("HX-Push-Url"), "/?app=440&sort=title")
	section := s.do("GET", "/?app=440", "HX-Request", "true", "HX-Target", "g440")
	lacks(t, section.Body.String(), `id="wrap"`)
	equal(t, section.Header().Get("HX-Push-Url"), "")
	lacks(t, s.get(t, "/?app=440&show=all"), "app=440") // the Items view has no single game
}

func TestTheSearchTextLeadsThePageTitle(t *testing.T) {
	s := mySite(t)
	has(t, s.get(t, "/"), "<title>Steam Points Shop Browser</title>")
	has(t, s.get(t, "/?q=sale"), "<title>sale - Steam Points Shop Browser</title>")
	has(t, s.get(t, "/?q=%3C%2Ftitle%3E%3Cb%3E"), "<title>&lt;/title&gt;&lt;b&gt; - Steam Points Shop Browser</title>")
}

func TestSmallGameSectionsShareARow(t *testing.T) {
	s := mySite(t)
	has(t, s.get(t, "/?type=Game+Profile"), `class="games"`, `<section class="sec u1" id="g1145360"`, `<h2 title="Hades">`)
	has(t, s.get(t, "/?type=Mini+Profile"), `<section class="sec u4" id="g1145360"`) // two double-width cards
	has(t, s.get(t, "/?q=me"), `<section class="sec u5" id="g440"`)                  // three single cards and one double-width card
	has(t, s.get(t, "/?type=Emoticon&steam=1"), `<section class="sec u6" id="g5612210"`)
	has(t, s.get(t, "/"), `<section class="sec" id="g1145360"`, `<section class="sec" id="g440"`)
	lacks(t, s.get(t, "/?show=all"), `class="games"`)
}

func TestTheSortSaysWhatItOrders(t *testing.T) {
	s := mySite(t)
	has(t, s.get(t, "/"), `for="sel-gsort">Games</label>`, `aria-label="Sort games by"`, `for="sel-sort">Items</label>`, `aria-label="Sort Items by"`,
		`href="/?dir=asc" hx-get="/?dir=asc" aria-label="Items: descending. Sort ascending" title="Descending"`, `href="/?gdir=desc" hx-get="/?gdir=desc" aria-label="Games: ascending. Sort descending" title="Ascending"`)
	flat := s.get(t, "/?show=all")
	has(t, flat, `aria-label="Sort Items by"`, `aria-label="Items: descending. Sort ascending"`)
	lacks(t, flat, "Sort games by", "<label class=\"dim small\" for=\"sel-sort\"")
	// an order that is not the usual one for what is sorted travels with the form
	has(t, s.get(t, "/?dir=asc"), `<input type="hidden" name="dir" value="asc">`)
	lacks(t, s.get(t, "/?dir=desc"), `name="dir"`)
}

func TestGamesSortByNameOrByItemCount(t *testing.T) {
	s := mySite(t)
	equal(t, headings(s.get(t, "/?games=all&steam=0&gdir=desc")), []string{"Team Fortress 2", "Hades", "Counter-Strike 2"})
	equal(t, headings(s.get(t, "/?steam=0&gsort=count")), []string{"Team Fortress 2", "Hades"}) // 35, then 28
	equal(t, headings(s.get(t, "/?steam=0&gsort=count&gdir=asc")), []string{"Hades", "Team Fortress 2"})
}

func TestThePhoneFilterSheetButtonCountsTheResults(t *testing.T) {
	has(t, mySite(t).get(t, "/"), `data-sheet>Show 90</button>`)
}

func TestAGameProfileCardSaysOnlyItsItemType(t *testing.T) {
	has(t, mySite(t).get(t, "/?type=Game+Profile"), `<span class="dim small">Game Profile</span><span class="cost">10,000 pts</span>`)
}

func TestEmptyStatesOfferAWayOut(t *testing.T) {
	s := mySite(t)
	body := s.get(t, "/?q=chicken&steam=0")
	has(t, body, "No matches",
		"1 in other games.", `href="/?games=all&amp;q=chicken&amp;steam=0"`, // Counter-Strike 2's "Chicken Dance"
		"1 in Steam Items.", `href="/?q=chicken"`) // the sale's "Chicken Scratch"
	body = s.get(t, "/?q=peppermint&steam=0")
	has(t, body, "No matches", "1 in Steam Items.", ">Steam Items</a>")
	lacks(t, body, "other games")
	body = s.get(t, "/?q=zzzz")
	has(t, body, "No matches", "Check the spelling, or try fewer words.", ">Reset</a>")
	lacks(t, body, "Try fewer filters")
	body = s.get(t, "/?q=zzzz&type=Emoticon")
	has(t, body, "Try fewer filters or a shorter search.", ">Reset</a>")
}

func TestUnusableParametersFallBackToDefaults(t *testing.T) {
	s := mySite(t)
	body := s.get(t, "/?sort=bogus&dir=up&gsort=bogus&gdir=x&max=7&show=sideways&type=Nope&games=some&steam=maybe&offset=-5&app=x")
	equal(t, status(body), "90 Items in 7 games")
	equal(t, headings(body)[:2], []string{"Steam Winter Sale 2026", "Hades"})
	equal(t, cards(body)[12], "Hades Profile")
}

func TestFormSubmissionBecomesACanonicalAddress(t *testing.T) {
	s := mySite(t)
	rec := s.do("GET", "/?f=1&q=&owned=1&steam=1&feat=1&type=Emoticon&type=Background&max=0&show=game&sort=cost&gsort=name", "HX-Request", "true")
	equal(t, rec.Header().Get("HX-Push-Url"), "/?type=Background%2CEmoticon")
	// every switch unticked: the form sends none of their fields
	rec = s.do("GET", "/?f=1&q=&max=0&show=game&sort=cost", "HX-Request", "true")
	equal(t, rec.Header().Get("HX-Push-Url"), "/?feat=0&games=all&steam=0")
}

func TestWithoutAProfileTheWholeCatalogueStaysBrowsable(t *testing.T) {
	s := newSite(t, "")
	body := s.get(t, "/")
	equal(t, status(body), "118 Items in 8 games")
	has(t, body, "set STEAM_API_KEY and STEAM_PROFILE (see the README)", `name="owned" value="1" disabled`)
	lacks(t, body, "Refresh games")
	if cc := s.do("GET", "/").Header().Get("Cache-Control"); strings.Contains(cc, "private") {
		t.Errorf("Cache-Control %q", cc)
	}
}

func TestAnEmptyOrPrivateLibrarySaysHowToFixIt(t *testing.T) {
	body := newSite(t, "76561198000000001").get(t, "/")
	has(t, body, "Steam returned no games for this account. If you own games, set Game details to Public", "Privacy Settings", "Refresh games", "disabled")
	equal(t, status(body), "118 Items in 8 games")
}

func TestRefreshMyGamesRefetchesAndReturnsToTheSameView(t *testing.T) {
	s := mySite(t)
	rec := s.do("POST", "/refresh-games", "Referer", "http://example.com/?q=spy&sort=title&junk=1", "Sec-Fetch-Site", "same-origin")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/?q=spy&sort=title" || s.lib.refreshes != 1 {
		t.Errorf("HTTP %d to %q after %d refreshes", rec.Code, rec.Header().Get("Location"), s.lib.refreshes)
	}
	rec = s.do("POST", "/refresh-games", "Sec-Fetch-Site", "cross-site")
	if rec.Code != http.StatusForbidden || s.lib.refreshes != 1 {
		t.Errorf("another site could trigger a refresh: HTTP %d", rec.Code)
	}
}

func TestBeforeTheFirstCatalogueExists(t *testing.T) {
	srv := &web.Server{Store: func() *catalogue.Store { return nil }, Identity: fakeIdentity(""), Library: &fakeLibrary{}}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Loading catalogue") {
		t.Errorf("HTTP %d", rec.Code)
	}
	refresh := `<meta http-equiv="refresh" content="30">`
	has(t, rec.Body.String(), refresh, "data-sheet>Done</button>")
	lacks(t, mySite(t).get(t, "/"), refresh)
}

func TestAnimationsAreOnlyEverFetchedOnRequest(t *testing.T) {
	body := mySite(t).get(t, "/?type=Animated+Sticker,Startup+Movie&show=all")
	has(t, body, `data-webm="https://shared.fastly.steamstatic.com/community_assets/images/items/1145360/`, `data-anim="https://shared.fastly.steamstatic.com/community_assets/images/items/440/`, "Play animation: Spy (Sneaky)")
	// the animated file is never what an image or video loads by itself
	for _, anim := range all(body, `data-(?:anim|webm)="([^"]*)"`) {
		if strings.Contains(body, `src="`+anim+`"`) {
			t.Errorf("animated file %s is loaded up front", anim)
		}
	}
}

func TestStaticFilesAndSecurityHeaders(t *testing.T) {
	s := mySite(t)
	for _, f := range []string{"/static/app.css", "/static/app.js", "/static/htmx-2.0.11.min.js", "/static/logo.svg"} {
		if rec := s.do("GET", f); rec.Code != 200 {
			t.Errorf("%s: HTTP %d", f, rec.Code)
		}
	}
	if csp := s.do("GET", "/").Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Errorf("Content-Security-Policy %q", csp)
	}
	if rec := s.do("GET", "/static/"); rec.Code == 200 && strings.Contains(rec.Body.String(), "page.html") {
		t.Errorf("the static folder lists more than static files")
	}
}

func TestGamesSortByDateNewestFirst(t *testing.T) {
	s := mySite(t)
	body := s.get(t, "/?gsort=new")
	// newest Items: Winter Collection 17 December 2026, the Winter Sale 15 December 2026, a 2019 sale's late Item of October 2025
	equal(t, headings(body)[:3], []string{"Winter Collection - 2026", "Steam Winter Sale 2026", "Winter Sale Event 2019"})
	has(t, body, `<option value="new" selected>Date</option>`, `href="/?gdir=asc&amp;gsort=new"`)
	equal(t, headings(s.get(t, "/?gsort=new&gdir=asc"))[0], "Team Fortress 2") // nothing newer than February 2021
}

func TestNewItemsCarryATagAndCanBeFilteredTo(t *testing.T) {
	s := mySite(t)
	const tag = `<span class="pill new">New</span>`
	// added since 8 October 2026: the Winter Sale's 19 listed Items (its auto-generated bundle is dropped) and the Winter Collection badge
	body := s.get(t, "/?new=1")
	equal(t, status(body), "20 Items in 2 games")
	equal(t, headings(body), []string{"Steam Winter Sale 2026", "Winter Collection - 2026"})
	has(t, body, `name="new" value="1" checked`, `title="Added since the Autumn Sale 2026 ended"`, `<span class="foot">Since the Autumn Sale 2026</span>`, "Filters (1)",
		`id="reset" href="/"`, `href="/?dir=asc&amp;new=1"`)
	equal(t, count(body, "Seasonal Badge"), "1")
	if n := strings.Count(s.get(t, "/?new=1&show=all"), tag); n != 20 {
		t.Errorf("%d cards tagged New, want 20", n)
	}

	old := s.get(t, "/?steam=0") // Hades and Team Fortress 2: nothing since 2023
	lacks(t, old, tag, `name="new" value="1" checked`, "new=1")
	has(t, s.get(t, "/?q=frosty"), tag, `, Game Profile, new, includes `)

	*s.now = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC) // before any Steam Sale on record has ended
	equal(t, status(s.get(t, "/?new=1")), "0 Items")
	lacks(t, s.get(t, "/"), tag, "Added since", "Since the")
}

func TestTheLatestFeaturedEventComesFirst(t *testing.T) {
	s := mySite(t)
	alphabetical := []string{"Hades", "Steam Deck", "Steam Winter Sale 2026", "Summer Collection - 2024", "Team Fortress 2", "Winter Collection - 2026", "Winter Sale Event 2019"}
	body := s.get(t, "/")
	equal(t, headings(body), []string{"Steam Winter Sale 2026", "Hades", "Steam Deck", "Summer Collection - 2024", "Team Fortress 2", "Winter Collection - 2026", "Winter Sale Event 2019"})
	const mark = `<span class="feat">Featured</span>`
	equal(t, strings.Count(body, mark), 1)
	has(t, body, `<h2 title="Steam Winter Sale 2026">Steam Winter Sale 2026</h2>`+mark+"</div>")
	has(t, s.do("GET", "/?app=5612210", "HX-Request", "true").Body.String(), mark) // opened with "All 19", it is still the Featured one
	for _, unfeatured := range []string{"/?feat=0", "/?q=sale", "/?gdir=desc", "/?gsort=new", "/?type=Seasonal+Badge"} {
		lacks(t, s.get(t, unfeatured), mark)
	}
	has(t, body, "All 19", `<span class="foot">Latest Steam event</span>`, `name="feat" value="1" checked`, `title="Show the latest Steam event first"`)
	lacks(t, body, "feat=0", ">Reset</a>")

	off := s.get(t, "/?feat=0")
	equal(t, headings(off), alphabetical)
	has(t, off, `href="/?dir=asc&amp;feat=0"`)
	lacks(t, off, `name="feat" value="1" checked`, "Filters (")         // an order, not a filter
	equal(t, headings(s.get(t, "/?f=1&owned=1&steam=1")), alphabetical) // the form, with the switch off

	equal(t, headings(s.get(t, "/?q=sale")), []string{"Steam Winter Sale 2026", "Winter Sale Event 2019"}) // a search is left alone
	equal(t, headings(s.get(t, "/?gdir=desc"))[0], "Winter Sale Event 2019")                               // so is any other order
	equal(t, headings(s.get(t, "/?type=Emoticon"))[0], "Steam Winter Sale 2026")                           // filters apply inside it
}

func TestEveryGameAppearsOnceAcrossPagesBehindTheFeaturedEvent(t *testing.T) {
	// the Winter Sale, with a Game Profile, and 45 games: three pages of 20 sections
	defs := []string{
		`{"appid":5612210,"defid":1,"type":1,"community_item_class":8,"point_cost":"5000","community_item_data":{"item_title":"Profile"}}`,
		`{"appid":5612210,"defid":2,"type":1,"community_item_class":3,"point_cost":"500","community_item_data":{"item_title":"Snow"}}`,
	}
	want := []string{"Steam Winter Sale 2026"}
	for app := 100; app < 145; app++ {
		defs = append(defs, fmt.Sprintf(`{"appid":%d,"defid":%d,"type":1,"community_item_class":3,"point_cost":"500","community_item_data":{"item_title":"Item"}}`, app, app))
		want = append(want, fmt.Sprintf("App %d", app)) // Steam's app list has no name for these
	}
	page := &fstest.MapFile{Data: []byte(`{"response":{"total_count":47,"definitions":[` + strings.Join(defs, ",") + `]}}`)}
	fake := steamtest.New(t)
	fake.Pages = fstest.MapFS{"all-start.json": page, "direct-start.json": page}
	s := siteOf(t, fake, "")

	body := s.get(t, "/")
	got := headings(body)
	pages := 1
	for next := all(body, `<div class="more" hx-get="([^"]*)"`); len(next) == 1; pages++ {
		body = s.do("GET", next[0], "HX-Request", "true").Body.String()
		got = append(got, headings(body)...)
		next = all(body, `<div class="more" hx-get="([^"]*)"`)
	}
	equal(t, got, want)
	equal(t, pages, 3)
}

func TestResetAppearsAfterAnyChangeAndReturnsToTheDefaultPage(t *testing.T) {
	s := mySite(t)
	const reset = `<a class="textbtn" id="reset" href="/" hx-get="/">Reset</a>`
	lacks(t, s.get(t, "/"), ">Reset</a>", ">Clear</a>")
	for _, changed := range []string{"/?q=zag", "/?type=Emoticon", "/?max=500", "/?steam=0", "/?new=1", "/?feat=0",
		"/?show=all", "/?sort=title", "/?dir=asc", "/?gsort=new", "/?gdir=desc", "/?games=all", "/?app=440"} {
		if body := s.get(t, changed); !strings.Contains(body, `</p>`+reset) {
			t.Errorf("%s: no Reset beside the count", changed)
		}
	}
	has(t, s.get(t, "/?q=nothing+matches+this"), `id="reset" href="/"`) // in the empty state too
}

// submit sends the page's form as a browser would, with some fields changed, and returns the address it leads to.
func (s site) submit(t *testing.T, from string, change url.Values) string {
	t.Helper()
	fields := url.Values{}
	for _, tag := range all(s.get(t, from), `(<input [^>]*name="[^>]*>)`) {
		if !strings.Contains(tag, " disabled") && (strings.Contains(tag, `type="hidden"`) || strings.Contains(tag, " checked")) {
			fields.Add(all(tag, `name="([^"]*)"`)[0], all(tag, `value="([^"]*)"`)[0])
		}
	}
	for name, values := range change {
		fields[name] = values
	}
	return s.do("GET", "/?"+fields.Encode(), "HX-Request", "true").Header().Get("HX-Push-Url")
}

func TestTheFeaturedSwitchIsDisabledWhereItCannotActAndKeepsItsValue(t *testing.T) {
	s := mySite(t)
	disabled := func(address string) bool {
		return strings.Contains(all(s.get(t, address), `(id="tg-feat"[^>]*>)`)[0], " disabled")
	}
	for _, usable := range []string{"/", "/?feat=0", "/?type=Emoticon", "/?new=1", "/?sort=title", "/?q=a"} {
		has(t, s.get(t, usable), `<span class="foot">Latest Steam event</span>`)
		if disabled(usable) {
			t.Errorf("%s: the Featured switch is disabled", usable)
		}
	}
	for where, reason := range map[string]string{
		"steam=0": "Needs Steam Items", "steam=0&q=sale&show=all&gsort=new": "Needs Steam Items", // the first thing to change
		"q=sale": "Not in search", "q=zzzz": "Not in search", "show=all": "Games view only",
		"gsort=new": "Only by Name, A to Z", "gsort=count": "Only by Name, A to Z", "gdir=desc": "Only by Name, A to Z",
	} {
		for _, feat := range []string{"", "&feat=0"} {
			address := "/?" + where + feat
			if !disabled(address) {
				t.Errorf("%s: the Featured switch is not disabled", address)
			}
			has(t, s.get(t, address), `<span class="foot">`+reason+`</span>`)
			lacks(t, s.get(t, address), "Latest Steam event")
			// another change made there leaves Featured as it was
			if next := s.submit(t, address, url.Values{"max": {"500"}}); strings.Contains(next, "feat=0") != (feat != "") {
				t.Errorf("%s: a later change leads to %s", address, next)
			}
		}
	}
	// there and back
	for _, start := range []string{"/", "/?feat=0"} {
		items := s.submit(t, start, url.Values{"show": {"all"}})
		equal(t, s.submit(t, items, url.Values{"show": {"game"}}), start)
	}
}

func TestTheGamesSortSurvivesAVisitToTheItemsView(t *testing.T) {
	s := mySite(t)
	for _, sort := range []string{"gsort=count", "gdir=asc&gsort=new", "gdir=desc"} {
		equal(t, s.submit(t, "/?"+sort+"&show=all", url.Values{"show": {"game"}}), "/?"+sort)
	}
}

func TestWithNoResultsTheSortsAreLeftOutButKept(t *testing.T) {
	s := mySite(t)
	for _, order := range []string{"", "dir=desc&gdir=asc&gsort=count&sort=title", "gdir=asc&gsort=new&sort=new"} {
		for _, show := range []string{"", "&show=all"} {
			address := "/?" + order + show + "&q=zzzz"
			body := s.get(t, address)
			lacks(t, body, "<select id=\"sel-sort\"", "<select id=\"sel-gsort\"", `class="dirbtn"`)
			has(t, body, `<p class="dim small">0 Items</p>`, ">Reset</a>", `id="fbtn"`)
			parsed, _ := url.ParseQuery(order + show)
			want := "/"
			if len(parsed) > 0 {
				want += "?" + parsed.Encode()
			}
			equal(t, s.submit(t, address, url.Values{"q": {""}}), want)
		}
	}
}

func TestAGameWithoutItemsSaysSo(t *testing.T) {
	s := mySite(t)
	body := s.get(t, "/?app=999999999")
	has(t, body, "No matches", "No Items for this game.")
	lacks(t, body, "Check the spelling")
	has(t, s.get(t, "/?app=440&q=zzzz"), "Check the spelling")
	has(t, s.get(t, "/?app=440&type=Chat+Effect"), "Try fewer filters.")
}

func TestTheAdviceNamesTheSearchOnlyWhenThereIsOne(t *testing.T) {
	s := mySite(t)
	for address, advice := range map[string]string{
		"/?app=440&type=Chat+Effect":        "Try fewer filters.",
		"/?app=440&type=Chat+Effect&q=a":    "Try fewer filters.", // one letter searches nothing
		"/?app=440&type=Chat+Effect&q=zzzz": "Try fewer filters or a shorter search.",
		"/?q=zzzz":                          "Check the spelling, or try fewer words.",
	} {
		has(t, s.get(t, address), "No matches", `<p class="dim">`+advice+`</p>`)
	}
}

func TestOneLetterSearchesNothing(t *testing.T) {
	s := mySite(t)
	body := s.get(t, "/?q=a")
	equal(t, headings(body), headings(s.get(t, "/")))
	has(t, body, `<span class="feat">Featured</span>`, `value="a"`)
	lacks(t, body, ">Reset</a>")
	has(t, s.get(t, "/?q=a&new=1"), ">Reset</a>")
}

func TestAWrongAddressAndAnUnreadableCatalogueGetAPageWithAWayBack(t *testing.T) {
	check := func(rec *httptest.ResponseRecorder, code int, title string) {
		t.Helper()
		if rec.Code != code || rec.Header().Get("Content-Type") != "text/html; charset=utf-8" {
			t.Errorf("%s: HTTP %d, %s", title, rec.Code, rec.Header().Get("Content-Type"))
		}
		has(t, rec.Body.String(), "<title>"+title+" - Steam Points Shop Browser</title>", `<header class="top"><p class="brand"><a href="/">`, `<a class="btn" href="/">Back to Steam Points Shop Browser</a>`)
	}
	check(mySite(t).do("GET", "/nope"), http.StatusNotFound, "Page not found")

	store := testStore(t)
	store().Close()
	srv := &web.Server{Store: store, Identity: fakeIdentity(""), Library: &fakeLibrary{}}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	check(rec, http.StatusInternalServerError, "The catalogue could not be read")
}

func TestSidebarOrder(t *testing.T) {
	aside := all(mySite(t).get(t, "/"), `(?s)<aside(.*)</aside>`)[0]
	equal(t, all(aside, `id="(tg-\w+|ty-0|sel-max|show-game|refresh-games)"`),
		[]string{"tg-owned", "tg-steam", "tg-feat", "tg-new", "ty-0", "sel-max", "show-game", "refresh-games"})
}
