// Package steamuser answers who the Steam account is (Identity) and which
// games that account owns (Library).
package steamuser

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"sync"
	"time"

	"steam_points_shop/internal/steamapi"
)

// ConfigIdentity is the private version's Identity: every request is for the
// one account named in the server's settings. SignIn is the public version's.
type ConfigIdentity struct {
	Profile string // a numeric Steam ID, or a profile link
	Key     string // Web API key, needed only to resolve a custom profile link
	BaseURL string
	Client  *http.Client

	mu      sync.Mutex
	id      string
	retryAt time.Time
}

var (
	numericID  = regexp.MustCompile(`^\d{17}$`)
	profileURL = regexp.MustCompile(`steamcommunity\.com/profiles/(\d{17})`)
	vanityURL  = regexp.MustCompile(`steamcommunity\.com/id/([^/?#\s]+)`)
)

// Account returns the configured account's Steam ID, if there is a usable one.
// A custom profile link is resolved through Steam once and then remembered.
func (c *ConfigIdentity) Account(*http.Request) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.id != "" || c.Profile == "" || time.Now().Before(c.retryAt) {
		return c.id, c.id != ""
	}
	if numericID.MatchString(c.Profile) {
		c.id = c.Profile
	} else if m := profileURL.FindStringSubmatch(c.Profile); m != nil {
		c.id = m[1]
	} else if m := vanityURL.FindStringSubmatch(c.Profile); m != nil {
		var res struct {
			Response struct {
				SteamID string `json:"steamid"`
			} `json:"response"`
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := steamapi.Get(ctx, c.Client, c.BaseURL, "/ISteamUser/ResolveVanityURL/v1/", url.Values{"key": {c.Key}, "vanityurl": {m[1]}}, &res)
		if err == nil && !numericID.MatchString(res.Response.SteamID) {
			err = fmt.Errorf("Steam knows no profile by that name")
		}
		if err != nil {
			slog.Warn("could not resolve the Steam profile link; trying again in a minute", "err", err)
			c.retryAt = time.Now().Add(time.Minute)
			return "", false
		}
		c.id = res.Response.SteamID
	} else {
		slog.Warn("STEAM_PROFILE is neither a 17-digit Steam ID nor a steamcommunity.com profile link")
		c.retryAt = time.Now().Add(24 * time.Hour)
	}
	return c.id, c.id != ""
}

// Games is an account's Owned Games as Steam last reported them.
// No IDs means Steam returned none: an empty library and a private one look the same.
type Games struct {
	IDs     []int64
	Names   map[int64]string
	Fetched time.Time
	fetch   int64
}

// Key changes whenever the list is fetched again.
func (g Games) Key() string { return strconv.FormatInt(g.fetch, 10) }

// Library fetches Owned Games from Steam's official endpoint and keeps each
// account's answer for a day.
type Library struct {
	Key     string // Web API key
	BaseURL string
	Client  *http.Client

	signedIn func(steamID string) bool // set by NewSignIn: only these accounts' games are kept

	mu      sync.Mutex
	cache   map[string]Games
	failed  map[string]failure
	fetches int64
}

// mayKeep is asked under mu, so an answer that arrives after the sign-out is not kept.
func (l *Library) mayKeep(steamID string) bool { return l.signedIn == nil || l.signedIn(steamID) }

// forget drops all that is kept about the account.
func (l *Library) forget(steamID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.cache, steamID)
	delete(l.failed, steamID)
}

// Owned returns the account's Owned Games, fetching them if the kept answer is over a day old.
// If Steam cannot be reached, an older answer is better than none.
func (l *Library) Owned(ctx context.Context, steamID string) (Games, error) {
	l.mu.Lock()
	kept, ok := l.cache[steamID]
	failed := l.failed[steamID]
	l.mu.Unlock()
	if ok && time.Since(kept.Fetched) < 24*time.Hour {
		return kept, nil
	}
	err := failed.err
	if time.Since(failed.at) > time.Minute { // while Steam is down, do not make every page wait for it
		var fresh Games
		if fresh, err = l.Refresh(ctx, steamID); err == nil {
			return fresh, nil
		}
		l.mu.Lock()
		if l.failed == nil {
			l.failed = map[string]failure{}
		}
		if l.mayKeep(steamID) {
			l.failed[steamID] = failure{time.Now(), err}
		}
		l.mu.Unlock()
	}
	if ok {
		return kept, nil
	}
	return Games{}, err
}

type failure struct {
	at  time.Time
	err error
}

// Refresh fetches the account's Owned Games from Steam now.
func (l *Library) Refresh(ctx context.Context, steamID string) (Games, error) {
	var res struct {
		Response struct {
			Games []struct {
				AppID int64  `json:"appid"`
				Name  string `json:"name"`
			} `json:"games"`
		} `json:"response"`
	}
	// include_family_licenses is left off: family-shared games are not Owned Games
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	q := url.Values{"key": {l.Key}, "steamid": {steamID}, "include_appinfo": {"true"}, "include_played_free_games": {"true"}}
	if err := steamapi.Get(ctx, l.Client, l.BaseURL, "/IPlayerService/GetOwnedGames/v1/", q, &res); err != nil {
		return Games{}, err
	}
	g := Games{Names: map[int64]string{}, Fetched: time.Now()}
	for _, game := range res.Response.Games {
		g.IDs = append(g.IDs, game.AppID)
		g.Names[game.AppID] = game.Name
	}
	l.mu.Lock()
	if l.cache == nil {
		l.cache = map[string]Games{}
	}
	l.fetches++
	g.fetch = l.fetches
	if l.mayKeep(steamID) {
		l.cache[steamID] = g
	}
	l.mu.Unlock()
	return g, nil
}
