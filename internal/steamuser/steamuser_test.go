package steamuser_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"steam_points_shop/internal/steamtest"
	"steam_points_shop/internal/steamuser"
)

const (
	me        = "76561198000000001"
	ownedPath = "/IPlayerService/GetOwnedGames/v1/"
)

var ctx = context.Background()

func library(fake *steamtest.Fake) *steamuser.Library {
	return &steamuser.Library{Key: steamtest.Key, BaseURL: fake.URL}
}

func TestLibraryReturnsOwnedGames(t *testing.T) {
	fake := steamtest.New(t)
	fake.Owned[me] = `{"response":{"game_count":2,"games":[{"appid":440,"name":"Team Fortress 2","playtime_forever":9},{"appid":1145360,"name":"Hades"}]}}`
	g, err := library(fake).Owned(ctx, me)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(g.IDs, []int64{440, 1145360}) || g.Names[1145360] != "Hades" {
		t.Errorf("got %+v", g)
	}
}

func TestLibraryReportsNoneForAnEmptyOrPrivateLibrary(t *testing.T) {
	fake := steamtest.New(t)
	fake.Owned[me] = `{"response":{}}`
	g, err := library(fake).Owned(ctx, me)
	if err != nil || len(g.IDs) != 0 {
		t.Errorf("got %+v, %v; want no games and no error", g, err)
	}
}

func TestLibraryKeepsAnAnswerForADayUnlessToldToRefresh(t *testing.T) {
	fake := steamtest.New(t)
	fake.Owned[me] = `{"response":{"games":[{"appid":440}]}}`
	lib := library(fake)
	first, _ := lib.Owned(ctx, me)
	again, _ := lib.Owned(ctx, me)
	if fake.HitCount(ownedPath) != 1 || first.Key() != again.Key() {
		t.Errorf("asked Steam %d times, want once", fake.HitCount(ownedPath))
	}

	fake.Set(func(f *steamtest.Fake) { f.Owned[me] = `{"response":{"games":[{"appid":440},{"appid":730}]}}` })
	fresh, err := lib.Refresh(ctx, me)
	if err != nil || len(fresh.IDs) != 2 || fresh.Key() == first.Key() {
		t.Errorf("forced refresh: %+v, %v", fresh, err)
	}
	if now, _ := lib.Owned(ctx, me); len(now.IDs) != 2 || fake.HitCount(ownedPath) != 2 {
		t.Errorf("the refreshed answer should be the kept one")
	}
}

func TestLibraryErrorNeverShowsTheKey(t *testing.T) {
	lib := &steamuser.Library{Key: "SECRETKEY", BaseURL: "http://127.0.0.1:1"} // nothing listens here
	_, err := lib.Owned(ctx, me)
	if err == nil || strings.Contains(err.Error(), "SECRETKEY") {
		t.Errorf("error %v", err)
	}
}

func TestIdentityAcceptsASteamIDOrAProfileLink(t *testing.T) {
	fake := steamtest.New(t)
	fake.Vanity["gaben"] = me
	for profile, want := range map[string]string{
		me: me,
		"https://steamcommunity.com/profiles/" + me + "/": me,
		"https://steamcommunity.com/id/gaben/":            me,
		"https://steamcommunity.com/id/nobody":            "",
		"not a profile":                                   "",
		"":                                                "",
	} {
		id := &steamuser.ConfigIdentity{Profile: profile, Key: steamtest.Key, BaseURL: fake.URL}
		got, ok := id.Account(nil)
		if got != want || ok != (want != "") {
			t.Errorf("%q: got %q, %v", profile, got, ok)
		}
	}
}

func TestIdentityResolvesAProfileLinkOnce(t *testing.T) {
	fake := steamtest.New(t)
	fake.Vanity["gaben"] = me
	id := &steamuser.ConfigIdentity{Profile: "steamcommunity.com/id/gaben", Key: steamtest.Key, BaseURL: fake.URL}
	id.Account(nil)
	id.Account(nil)
	if n := fake.HitCount("/ISteamUser/ResolveVanityURL/v1/"); n != 1 {
		t.Errorf("asked Steam %d times, want once", n)
	}
}
