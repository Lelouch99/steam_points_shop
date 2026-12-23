package web_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"steam_points_shop/internal/catalogue"
	"steam_points_shop/internal/steamtest"
	"steam_points_shop/internal/steamuser"
	"steam_points_shop/internal/web"
)

const (
	visitor    = "76561198000000002"
	openIDPath = "/openid/login"
	gamesPath  = "/IPlayerService/GetOwnedGames/v1/"
)

// publicSite is the public version with a fake Steam behind it, and a clock the test moves.
type publicSite struct {
	http.Handler
	address string
	steam   *steamtest.Fake
	now     time.Time
}

func newPublicSite(t *testing.T, address string) *publicSite {
	t.Helper()
	p := &publicSite{address: address, steam: steamtest.New(t), now: time.Now()}
	p.steam.SignedIn = visitor
	p.steam.Owned[visitor] = `{"response":{"games":[{"appid":440,"name":"Team Fortress 2"}]}}`
	lib := &steamuser.Library{Key: steamtest.Key, BaseURL: p.steam.URL}
	in, err := steamuser.NewSignIn(address, lib)
	if err != nil {
		t.Fatal(err)
	}
	in.BaseURL, in.Now = p.steam.URL, func() time.Time { return p.now }
	srv := &web.Server{Store: testStore(t), Identity: in, Library: lib, SignIn: in, Contact: "operator@example.com"}
	p.Handler = srv.Handler()
	return p
}

func testStore(t *testing.T) func() *catalogue.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "catalogue.db")
	im := &catalogue.Importer{BaseURL: steamtest.New(t).URL, Key: steamtest.Key, Pace: time.Microsecond}
	if err := im.Import(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	store, err := catalogue.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return func() *catalogue.Store { return store }
}

// browser keeps the site's cookies, as a visitor's browser would.
type browser struct {
	*publicSite
	cookies map[string]*http.Cookie
}

func (p *publicSite) browser() *browser { return &browser{p, map[string]*http.Cookie{}} }

func (b *browser) do(method, target string, header ...string) *httptest.ResponseRecorder {
	for _, c := range b.cookies {
		header = append(header, "Cookie", c.Name+"="+c.Value)
	}
	req := httptest.NewRequest(method, target, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Add(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	b.ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(b.cookies, c.Name)
		} else {
			b.cookies[c.Name] = c
		}
	}
	return rec
}

// throughSteam goes to Steam's sign-in page and returns the address Steam sends the visitor back to.
func (b *browser) throughSteam(t *testing.T) *url.URL {
	t.Helper()
	rec := b.do("GET", "/auth/login")
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), b.steam.URL+openIDPath+"?") {
		t.Fatalf("sign-in: HTTP %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	resp, err := http.DefaultTransport.RoundTrip(httptest.NewRequest("GET", rec.Header().Get("Location"), nil))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	back, err := resp.Location()
	if err != nil || !strings.HasPrefix(back.String(), b.address+"/auth/callback?") {
		t.Fatalf("Steam sent the visitor to %v, %v", back, err)
	}
	return back
}

func (b *browser) signIn(t *testing.T) {
	t.Helper()
	rec := b.do("GET", b.throughSteam(t).RequestURI())
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("callback: HTTP %d to %q", rec.Code, rec.Header().Get("Location"))
	}
}

func (b *browser) signedIn() bool {
	return strings.Contains(b.do("GET", "/").Body.String(), ">Sign out</button>")
}

func TestSignInThroughSteamFiltersByTheVisitorsGames(t *testing.T) {
	site := newPublicSite(t, "https://shop.example.com")
	b := site.browser()

	rec := b.do("GET", "/")
	body := rec.Body.String()
	equal(t, status(body), "118 Items in 8 games")
	has(t, body, "Sign in through Steam to filter by the games you own.", `name="owned" value="1" disabled`,
		`<a class="signin" href="/auth/login"><img src="https://community.akamai.steamstatic.com/public/images/signinthroughsteam/sits_01.png" alt="Sign in through Steam"`,
		`href="/privacy"`)
	lacks(t, body, "Refresh games", "Sign out", "STEAM_API_KEY")
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "img-src 'self' https://community.akamai.steamstatic.com https://shared") {
		t.Errorf("Content-Security-Policy %q", csp)
	}
	equal(t, rec.Header().Get("Cache-Control"), "no-cache")
	equal(t, rec.Header().Get("Strict-Transport-Security"), "max-age=31536000")
	if vary := strings.Join(rec.Header().Values("Vary"), ","); !strings.Contains(vary, "Cookie") || !strings.Contains(vary, "HX-Request") {
		t.Errorf("Vary %q", vary)
	}

	b.signIn(t)
	c := b.cookies["__Host-steam_points_shop-session"]
	if len(b.cookies) != 1 || c == nil || len(c.Value) != 64 || !c.HttpOnly || !c.Secure || c.Path != "/" || c.Domain != "" || c.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookies after signing in: %v", b.cookies)
	}
	rec = b.do("GET", "/?steam=0")
	equal(t, headings(rec.Body.String()), []string{"Team Fortress 2"})
	has(t, rec.Body.String(), "Refresh games", "Sign out")
	lacks(t, rec.Body.String(), "/auth/login", visitor)
	for _, path := range []string{"/", "/?show=all", "/privacy", "/static/app.css", "/nowhere"} {
		equal(t, b.do("GET", path).Header().Get("Cache-Control"), "private, no-store")
	}
	if other := site.browser(); other.signedIn() {
		t.Error("another visitor got the session")
	}
}

// Steam confirms everything here, so what refuses an answer is the site's own check.
func TestEachCheckOnSteamsAnswer(t *testing.T) {
	const other = "https://steamcommunity.com/openid/id/76561198000000003"
	set := func(kv ...string) func(url.Values) {
		return func(q url.Values) {
			for i := 0; i < len(kv); i += 2 {
				q.Set(kv[i], kv[i+1])
			}
		}
	}
	both := func(id string) func(url.Values) { return set("openid.claimed_id", id, "openid.identity", id) }
	unsigned := func(field string) func(url.Values) {
		return func(q url.Values) {
			q.Set("openid.signed", strings.Replace(q.Get("openid.signed"), ","+field, "", 1))
		}
	}
	nonce := func(age time.Duration) func(url.Values) {
		return set("openid.response_nonce", time.Now().Add(-age).UTC().Format(time.RFC3339)+"abc")
	}
	for name, c := range map[string]struct {
		change func(url.Values)
		ok     bool
	}{
		"untouched":                    {set(), true},
		"four-minute-old nonce":        {nonce(4 * time.Minute), true},
		"wrong state":                  {set("state", strings.Repeat("0", 64)), false},
		"no state":                     {func(q url.Values) { q.Del("state") }, false},
		"cancelled":                    {set("openid.mode", "cancel"), false},
		"another endpoint":             {set("openid.op_endpoint", "https://steam.example.net/openid/login"), false},
		"another site's answer":        {set("openid.return_to", "https://other.example.com/auth/callback"), false},
		"another state's answer":       {set("openid.return_to", "https://shop.example.com/auth/callback?state=0"), false},
		"identity differs":             {set("openid.identity", other), false},
		"claimed id differs":           {set("openid.claimed_id", other), false},
		"account on another host":      {both("https://steam.example.net/openid/id/" + visitor), false},
		"account at a look-alike host": {both("https://steamcommunityxcom/openid/id/" + visitor), false},
		"account over http":            {both("http://steamcommunity.com/openid/id/" + visitor), false},
		"account with a prefix":        {both("https://example.net/?https://steamcommunity.com/openid/id/" + visitor), false},
		"account with a tail":          {both("https://steamcommunity.com/openid/id/" + visitor + "1"), false},
		"account with a new line":      {both("https://steamcommunity.com/openid/id/" + visitor + "\n"), false},
		"no account":                   {both(""), false},
		"claimed_id unsigned":          {unsigned("claimed_id"), false},
		"identity unsigned":            {unsigned("identity"), false},
		"return_to unsigned":           {unsigned("return_to"), false},
		"response_nonce unsigned":      {unsigned("response_nonce"), false},
		"op_endpoint unsigned":         {unsigned("op_endpoint"), false},
		"old nonce":                    {nonce(6 * time.Minute), false},
		"nonce from the future":        {nonce(-6 * time.Minute), false},
		"no time in the nonce":         {set("openid.response_nonce", "abc"), false},
		"a field twice":                {func(q url.Values) { q.Add("openid.claimed_id", other) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			b := newPublicSite(t, "https://shop.example.com").browser()
			b.steam.ConfirmAll = true
			back := b.throughSteam(t)
			q := back.Query()
			c.change(q)
			before := b.steam.HitCount(openIDPath)
			rec := b.do("GET", "/auth/callback?"+q.Encode())
			asked := b.steam.HitCount(openIDPath) - before
			if c.ok {
				if rec.Code != http.StatusSeeOther || asked != 1 || !b.signedIn() {
					t.Errorf("HTTP %d, asked Steam %d times", rec.Code, asked)
				}
				return
			}
			if rec.Code != http.StatusBadRequest || asked != 0 || len(b.cookies) != 0 || b.signedIn() {
				t.Errorf("HTTP %d, asked Steam %d times, cookies %v", rec.Code, asked, b.cookies)
			}
			has(t, rec.Body.String(), "Sign-in did not work", `<a class="btn" href="/">`)
		})
	}
}

func TestAnAnswerNeedsTheStateCookieItWasMadeFor(t *testing.T) {
	site := newPublicSite(t, "https://shop.example.com")
	site.steam.ConfirmAll = true
	b := site.browser()
	back := b.throughSteam(t).RequestURI()

	victim := site.browser() // lured to someone else's answer
	if rec := victim.do("GET", back); rec.Code != http.StatusBadRequest || victim.signedIn() {
		t.Errorf("without the cookie: HTTP %d", rec.Code)
	}
	q := b.throughSteam(t).Query()
	q.Set("state", "") // as empty as the cookie that is not there
	q.Set("openid.return_to", "https://shop.example.com/auth/callback?state=")
	if rec := victim.do("GET", "/auth/callback?"+q.Encode()); rec.Code != http.StatusBadRequest || victim.signedIn() {
		t.Errorf("without a cookie or a state: HTTP %d", rec.Code)
	}
	back = b.throughSteam(t).RequestURI()
	b.do("GET", back)
	b.do("POST", "/auth/logout")
	if rec := b.do("GET", back); rec.Code != http.StatusBadRequest || b.signedIn() {
		t.Errorf("a second time: HTTP %d", rec.Code)
	}
}

func TestOnlyAnAnswerSteamConfirmsSignsIn(t *testing.T) {
	b := newPublicSite(t, "https://shop.example.com").browser()
	const other = "https://steamcommunity.com/openid/id/76561198000000003"
	back := b.throughSteam(t)
	q := back.Query()
	q.Set("openid.claimed_id", other) // passes every check but Steam's own
	q.Set("openid.identity", other)
	before := b.steam.HitCount(openIDPath)
	rec := b.do("GET", "/auth/callback?"+q.Encode())
	if rec.Code != http.StatusBadRequest || b.signedIn() || b.steam.HitCount(openIDPath) != before+1 {
		t.Errorf("a forged account: HTTP %d", rec.Code)
	}
}

func TestSignInsAreCheckedAtMostTwiceASecond(t *testing.T) {
	site := newPublicSite(t, "https://shop.example.com")
	for range 2 {
		site.browser().signIn(t)
	}
	b := site.browser()
	back := b.throughSteam(t).RequestURI()
	before := site.steam.HitCount(openIDPath)
	if rec := b.do("GET", back); rec.Code != http.StatusTooManyRequests || site.steam.HitCount(openIDPath) != before {
		t.Errorf("third in a second: HTTP %d", rec.Code)
	}
	site.now = site.now.Add(time.Second)
	if rec := b.do("GET", back); rec.Code != http.StatusSeeOther || !b.signedIn() { // the visitor reloads the page
		t.Errorf("a second later: HTTP %d", rec.Code)
	}
}

func TestALookAlikeFieldCannotNameAnotherAccount(t *testing.T) {
	b := newPublicSite(t, "https://shop.example.com").browser()
	const victim = "https://steamcommunity.com/openid/id/76561198000000003"
	q := b.throughSteam(t).Query()
	for _, field := range []string{"openid.claimed_id", "openid.identity"} {
		q.Set(field+"\x00", q.Get(field)) // the visitor's own account, which Steam did sign
		q.Set(field, victim)
	}
	if rec := b.do("GET", "/auth/callback?"+q.Encode()); rec.Code != http.StatusBadRequest || b.signedIn() {
		t.Errorf("HTTP %d", rec.Code)
	}
}

func TestAnAnswerIsAcceptedOnceEvenIfSteamConfirmsItAgain(t *testing.T) {
	site := newPublicSite(t, "https://shop.example.com")
	site.steam.ConfirmAll = true
	b := site.browser()
	back := b.throughSteam(t)
	thief := site.browser() // has the address, so can make the matching cookie
	thief.cookies["state"] = &http.Cookie{Name: "__Host-steam_points_shop-state", Value: back.Query().Get("state")}
	b.do("GET", back.RequestURI())
	if !b.signedIn() {
		t.Fatal("the first use should work")
	}
	site.now = site.now.Add(4 * time.Minute)
	if rec := thief.do("GET", back.RequestURI()); rec.Code != http.StatusBadRequest || thief.signedIn() {
		t.Errorf("second use: HTTP %d", rec.Code)
	}
}

func TestOnlySteamsOwnAddressConfirms(t *testing.T) {
	b := newPublicSite(t, "https://shop.example.com").browser()
	b.steam.Moved = true
	rec := b.do("GET", b.throughSteam(t).RequestURI())
	if rec.Code != http.StatusBadRequest || b.signedIn() || b.steam.HitCount("/elsewhere") != 0 {
		t.Errorf("a redirect was followed: HTTP %d", rec.Code)
	}
}

func TestSignOutWorksForAnOlderBrowserWhenTheTunnelChangesHost(t *testing.T) {
	b := newPublicSite(t, "https://Shop.example.com").browser() // requests arrive with Host example.com
	if rec := b.do("POST", "/auth/logout", "Origin", "https://shop.example.com"); rec.Code != http.StatusSeeOther {
		t.Errorf("from the site itself: HTTP %d", rec.Code)
	}
	if rec := b.do("POST", "/auth/logout", "Origin", "https://other.example.com"); rec.Code != http.StatusForbidden {
		t.Errorf("from another site: HTTP %d", rec.Code)
	}
}

func TestSignOutEndsTheSessionAndForgetsTheGames(t *testing.T) {
	b := newPublicSite(t, "https://shop.example.com").browser()
	b.signIn(t)
	b.do("GET", "/")
	b.do("GET", "/")
	equal(t, b.steam.HitCount(gamesPath), 1)
	old := *b.cookies["__Host-steam_points_shop-session"]

	if rec := b.do("POST", "/auth/logout", "Sec-Fetch-Site", "cross-site"); rec.Code != http.StatusForbidden || !b.signedIn() {
		t.Errorf("another site could sign the visitor out: HTTP %d", rec.Code)
	}
	rec := b.do("POST", "/auth/logout", "Sec-Fetch-Site", "same-origin")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" || len(b.cookies) != 0 {
		t.Errorf("HTTP %d to %q, cookies %v", rec.Code, rec.Header().Get("Location"), b.cookies)
	}
	b.cookies[old.Name] = &old
	if b.signedIn() {
		t.Error("the old cookie still works")
	}
	b.signIn(t)
	b.do("GET", "/")
	equal(t, b.steam.HitCount(gamesPath), 2) // the kept answer was gone
}

func TestSigningInAgainEndsTheEarlierSession(t *testing.T) {
	b := newPublicSite(t, "https://shop.example.com").browser()
	b.signIn(t)
	old := *b.cookies["__Host-steam_points_shop-session"]
	b.signIn(t)
	if !b.signedIn() || b.cookies[old.Name].Value == old.Value {
		t.Error("the second sign-in did not start a new session")
	}
	b.cookies[old.Name] = &old
	if b.signedIn() {
		t.Error("the earlier session still works")
	}
}

func TestASessionEndsAfterThirtyIdleDays(t *testing.T) {
	b := newPublicSite(t, "https://shop.example.com").browser()
	b.signIn(t)
	for range 2 { // each request starts the 30 days again
		b.now = b.now.Add(29 * 24 * time.Hour)
		if !b.signedIn() {
			t.Fatal("signed out after 29 days")
		}
	}
	b.now = b.now.Add(30 * 24 * time.Hour)
	if b.signedIn() {
		t.Error("still signed in after 30 idle days")
	}
}

func TestAVisitorsRefreshCountsOnceAMinute(t *testing.T) {
	b := newPublicSite(t, "https://shop.example.com").browser()
	b.do("POST", "/refresh-games")
	equal(t, b.steam.HitCount(gamesPath), 0) // nobody is signed in
	b.signIn(t)
	for range 3 {
		if rec := b.do("POST", "/refresh-games"); rec.Code != http.StatusSeeOther {
			t.Errorf("HTTP %d", rec.Code)
		}
	}
	equal(t, b.steam.HitCount(gamesPath), 1)
	b.now = b.now.Add(time.Minute)
	b.do("POST", "/refresh-games")
	equal(t, b.steam.HitCount(gamesPath), 2)
}

func TestAVisitOverPlainHTTPIsSentToHTTPS(t *testing.T) {
	b := newPublicSite(t, "https://shop.example.com").browser()
	rec := b.do("GET", "/auth/login?x=1", "X-Forwarded-Proto", "http")
	equal(t, rec.Code, http.StatusPermanentRedirect)
	equal(t, rec.Header().Get("Location"), "https://shop.example.com/auth/login?x=1")
	equal(t, len(b.cookies), 0)
	equal(t, b.do("GET", "/", "X-Forwarded-Proto", "https").Code, http.StatusOK)
}

func TestLocalTryOutWorksOverHTTP(t *testing.T) {
	b := newPublicSite(t, "http://localhost:8099").browser()
	b.signIn(t)
	if c := b.cookies["steam_points_shop-session"]; c == nil || c.Secure || !b.signedIn() {
		t.Errorf("cookies %v", b.cookies)
	}
	equal(t, b.do("GET", "/").Header().Get("Strict-Transport-Security"), "")
}

func TestPrivacyPage(t *testing.T) {
	b := newPublicSite(t, "https://shop.example.com").browser()
	rec := b.do("GET", "/privacy")
	equal(t, rec.Code, 200)
	has(t, rec.Body.String(), "Steam ID", "30 days", "restarts", "Game details", "operator@example.com", `<header class="top"><p class="brand"><a href="/">`)
	lacks(t, rec.Body.String(), "Back to")
}

func TestThePrivateVersionHasNoSignIn(t *testing.T) {
	s := mySite(t)
	for _, r := range [][2]string{{"GET", "/auth/login"}, {"GET", "/auth/callback"}, {"POST", "/auth/logout"}, {"GET", "/privacy"}} {
		equal(t, s.do(r[0], r[1]).Code, http.StatusNotFound)
	}
	for _, s := range []site{s, newSite(t, "")} {
		rec := s.do("GET", "/")
		lacks(t, rec.Body.String(), "/auth/", "/privacy", "Sign in", "Sign out")
		equal(t, rec.Header().Get("Vary"), "HX-Request, HX-Target")
		equal(t, rec.Header().Get("Strict-Transport-Security"), "")
		if csp := rec.Header().Get("Content-Security-Policy"); strings.Contains(csp, "akamai") {
			t.Errorf("Content-Security-Policy %q", csp)
		}
	}
}

func TestTheLogNeverNamesAVisitor(t *testing.T) {
	var log bytes.Buffer
	usual := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(usual)

	b := newPublicSite(t, "https://shop.example.com").browser()
	b.steam.Set(func(f *steamtest.Fake) { delete(f.Owned, visitor) }) // Steam refuses the games
	b.signIn(t)
	b.do("GET", "/")
	b.do("POST", "/refresh-games")
	token := b.cookies["__Host-steam_points_shop-session"].Value
	b.do("GET", b.throughSteam(t).RequestURI()+"&openid.mode=again")
	if !strings.Contains(log.String(), "a sign-in did not work") || !strings.Contains(log.String(), "could not fetch Owned Games") {
		t.Errorf("the failures were not logged: %s", log.String())
	}
	lacks(t, log.String(), visitor, token, steamtest.Key)
}
