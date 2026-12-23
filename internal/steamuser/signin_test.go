package steamuser_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"steam_points_shop/internal/steamtest"
	"steam_points_shop/internal/steamuser"
)

func TestPublicAddressMustBeAnHTTPSOrigin(t *testing.T) {
	for address, ok := range map[string]bool{
		"https://shop.example.com":         true,
		"https://shop.example.com/":        true,
		"https://shop.example.com:8443":    true,
		"http://localhost:8099":                  true,
		"http://127.0.0.1:8099":                  true,
		"http://shop.example.com":          false,
		"http://localhost.example.com":           false,
		"ftp://localhost":                        false,
		"https://shop.example.com/shop":    false,
		"https://shop.example.com?a=b":     false,
		"https://me:pass@shop.example.com": false,
		"shop.example.com":                 false,
		"https://":                               false,
	} {
		if _, err := steamuser.NewSignIn(address, &steamuser.Library{}); (err == nil) != ok {
			t.Errorf("%q: error %v", address, err)
		}
	}
}

// visitors is a site whose Steam confirms whatever it is asked, and whose clock the test moves.
func visitors(t *testing.T) (*steamuser.SignIn, *steamuser.Library, *steamtest.Fake, *time.Time) {
	fake := steamtest.New(t)
	fake.ConfirmAll = true
	lib := library(fake)
	in, err := steamuser.NewSignIn("http://localhost", lib)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	in.BaseURL, in.Now = fake.URL, func() time.Time { return now }
	return in, lib, fake, &now
}

// enter signs an account in and returns a request that carries its session.
func enter(t *testing.T, in *steamuser.SignIn, steamID string, now time.Time) *http.Request {
	t.Helper()
	id := "https://steamcommunity.com/openid/id/" + steamID
	r := httptest.NewRequest("GET", "/auth/callback?"+url.Values{
		"state":                 {"s"},
		"openid.mode":           {"id_res"},
		"openid.op_endpoint":    {"https://steamcommunity.com/openid/login"},
		"openid.claimed_id":     {id},
		"openid.identity":       {id},
		"openid.return_to":      {"http://localhost/auth/callback?state=s"},
		"openid.response_nonce": {now.UTC().Format(time.RFC3339) + "x"},
		"openid.signed":         {"op_endpoint,claimed_id,identity,return_to,response_nonce"},
	}.Encode(), nil)
	r.AddCookie(&http.Cookie{Name: "steam_points_shop-state", Value: "s"})
	w := httptest.NewRecorder()
	if err := in.Finish(w, r); err != nil {
		t.Fatal(err)
	}
	next := httptest.NewRequest("GET", "/", nil)
	for _, c := range w.Result().Cookies() {
		if c.MaxAge > 0 {
			next.AddCookie(c)
		}
	}
	return next
}

func TestPastTenThousandSessionsTheLongestIdleEnds(t *testing.T) {
	in, _, _, now := visitors(t)
	var first, second *http.Request
	for i := range 10_000 {
		r := enter(t, in, fmt.Sprint(76561198000000000+i), *now)
		switch i {
		case 0:
			first = r
		case 1:
			second = r
		}
		*now = now.Add(time.Second)
	}
	if _, ok := in.Account(first); !ok { // and is now the latest to make a request
		t.Fatal("a session ended before the limit")
	}
	enter(t, in, "76561199000000000", *now)
	if _, ok := in.Account(first); !ok {
		t.Error("a session in use ended")
	}
	if _, ok := in.Account(second); ok {
		t.Error("the longest-idle session should have ended")
	}
}

func TestAnAccountsEleventhSessionEndsItsLongestIdleOne(t *testing.T) {
	in, _, _, now := visitors(t)
	enterNext := func(steamID string) *http.Request {
		*now = now.Add(time.Second)
		return enter(t, in, steamID, *now)
	}
	other := enterNext("76561198000000009") // idle for longest of all
	var mine []*http.Request
	for range 10 {
		mine = append(mine, enterNext(me))
	}
	if _, ok := in.Account(mine[0]); !ok { // and is now the latest to make a request
		t.Fatal("a session ended before the limit")
	}
	mine = append(mine, enterNext(me))
	for i, r := range mine {
		if _, ok := in.Account(r); ok != (i != 1) {
			t.Errorf("session %d: live is %v", i, ok)
		}
	}
	if _, ok := in.Account(other); !ok {
		t.Error("another account's session ended")
	}
}

func TestOwnedGamesAreKeptOnlyWhileTheAccountHasASession(t *testing.T) {
	in, lib, fake, now := visitors(t)
	fake.Owned[me] = `{"response":{"games":[{"appid":440}]}}`
	asked := func(want int, when string) {
		t.Helper()
		if _, err := lib.Owned(ctx, me); err != nil {
			t.Fatal(err)
		}
		if n := fake.HitCount(ownedPath); n != want {
			t.Errorf("%s: asked Steam %d times in all, want %d", when, n, want)
		}
	}
	phone := enter(t, in, me, *now)
	asked(1, "signed in")
	asked(1, "again")

	*now = now.Add(20 * 24 * time.Hour)
	desktop := enter(t, in, me, *now)
	*now = now.Add(10 * 24 * time.Hour)
	if _, ok := in.Account(phone); ok {
		t.Error("a session idle for 30 days should have ended")
	}
	asked(1, "one session left")

	*now = now.Add(20*24*time.Hour - time.Second)
	if _, ok := in.Account(desktop); !ok {
		t.Error("a session idle for under 30 days should not have ended")
	}
	*now = now.Add(30 * 24 * time.Hour)
	in.Account(httptest.NewRequest("GET", "/", nil)) // any visitor's request
	asked(2, "no session left")
	asked(3, "an answer that arrives after the last session ended is not kept")
}
