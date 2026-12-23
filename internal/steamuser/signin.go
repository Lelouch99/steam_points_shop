package steamuser

import (
	"container/list"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	steamCommunity = "https://steamcommunity.com"
	openIDPath     = "/openid/login"
	openIDSpec     = "http://specs.openid.net/auth/2.0"

	maxIdle     = 30 * 24 * time.Hour
	maxSessions = 10_000
	maxDevices  = 10 // sessions one account may have
)

// SignIn is the public version's Identity: each visitor is the account that
// Sign in through Steam (Steam's OpenID 2.0) confirmed for them. Sessions live
// in memory only, and an account's Owned Games are dropped with its last one.
type SignIn struct {
	BaseURL string           // for tests: stands in for https://steamcommunity.com
	Now     func() time.Time // for tests: stands in for time.Now

	publicURL string
	library   *Library

	mu       sync.Mutex
	sessions map[string]*list.Element // by token
	recent   list.List                // of *session, the latest request first
	accounts map[string]*account      // by Steam ID, while it has a session
	asked    [2]time.Time             // when Steam was last asked to confirm an answer, oldest first
	used     map[string]time.Time     // nonces of accepted answers, and when; at most two a second for ten minutes
}

type session struct {
	token, steamID string
	used           time.Time
}

type account struct {
	sessions  int
	refreshed time.Time
}

// ErrBusy means too many visitors are signing in at once.
var ErrBusy = errors.New("too many sign-ins at once")

// NewSignIn returns the Identity for the site at publicURL, such as
// https://shop.example.com. From here on lib keeps Owned Games only for
// accounts that are signed in.
func NewSignIn(publicURL string, lib *Library) (*SignIn, error) {
	publicURL = strings.ToLower(strings.TrimSuffix(publicURL, "/")) // as browsers write an origin
	u, err := url.Parse(publicURL)
	if err != nil || u.Hostname() == "" || publicURL != u.Scheme+"://"+u.Host {
		return nil, errors.New("it must be an address without a path, such as https://shop.example.com")
	}
	if local := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"; u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return nil, errors.New("it must start with https:// (http:// works only for localhost and 127.0.0.1)")
	}
	s := &SignIn{publicURL: publicURL, library: lib, sessions: map[string]*list.Element{}, accounts: map[string]*account{}, used: map[string]time.Time{}}
	lib.signedIn = s.signedIn
	return s, nil
}

// Origin is the site's public address, without a slash at the end.
func (s *SignIn) Origin() string { return s.publicURL }

// HTTPS reports whether the site's public address is https.
func (s *SignIn) HTTPS() bool { return strings.HasPrefix(s.publicURL, "https:") }

// Account returns the Steam ID of the session the request carries, if it has a live one.
func (s *SignIn) Account(r *http.Request) (string, bool) {
	s.expire()
	token := s.cookie(r, "session")
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.sessions[token]
	if !ok {
		return "", false
	}
	ses := e.Value.(*session)
	ses.used = s.now()
	s.recent.MoveToFront(e)
	return ses.steamID, true
}

// MayRefresh reports whether a signed-in account may have its Owned Games
// fetched again now, which is once a minute, and counts it as done.
func (s *SignIn) MayRefresh(steamID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.accounts[steamID]
	if a == nil || s.now().Sub(a.refreshed) < time.Minute {
		return false
	}
	a.refreshed = s.now()
	return true
}

// Start sends the visitor to Steam's sign-in page.
func (s *SignIn) Start(w http.ResponseWriter, r *http.Request) {
	state := newToken()
	s.setCookie(w, "state", state, 600)
	http.Redirect(w, r, s.steam()+"?"+url.Values{
		"openid.ns":         {openIDSpec},
		"openid.mode":       {"checkid_setup"},
		"openid.return_to":  {s.callback(state)},
		"openid.realm":      {s.publicURL},
		"openid.identity":   {openIDSpec + "/identifier_select"},
		"openid.claimed_id": {openIDSpec + "/identifier_select"},
	}.Encode(), http.StatusFound)
}

// Finish checks the answer the visitor brought back from Steam and starts a
// session. On any error there is no new session; the error never holds a Steam ID.
func (s *SignIn) Finish(w http.ResponseWriter, r *http.Request) error {
	state := s.cookie(r, "state")
	steamID, err := s.verify(r, state)
	if err != ErrBusy { // Steam was not asked then, so loading the page again may still work
		s.setCookie(w, "state", "", -1) // otherwise a state works once
	}
	if err != nil {
		return err
	}
	token := newToken()
	s.mu.Lock()
	s.sessions[token] = s.recent.PushFront(&session{token, steamID, s.now()})
	if s.accounts[steamID] == nil {
		s.accounts[steamID] = &account{}
	}
	s.accounts[steamID].sessions++
	s.mu.Unlock()
	s.end(s.cookie(r, "session")) // the browser is about to lose its earlier session, if it had one
	s.end(s.surplus(steamID))
	s.expire() // the new session may be one too many
	// Idle time is counted here, not by the browser, which may keep a cookie for 400 days at most.
	s.setCookie(w, "session", token, 400*24*60*60)
	return nil
}

// Stop ends the request's session and forgets the account's Owned Games.
func (s *SignIn) Stop(w http.ResponseWriter, r *http.Request) {
	if id := s.end(s.cookie(r, "session")); id != "" {
		s.library.forget(id)
	}
	s.setCookie(w, "session", "", -1)
}

var claimedID = regexp.MustCompile(`^https://steamcommunity\.com/openid/id/(\d{17})$`)

// verify returns the Steam ID in Steam's answer, once every check has passed.
// Steam itself is asked last, and only ever at its fixed address.
func (s *SignIn) verify(r *http.Request, state string) (string, error) {
	q := r.URL.Query()
	if state == "" || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
		return "", errors.New("the state is not the one this browser was given")
	}
	// Only these names go on to Steam: it might read a look-alike, such as one with a
	// zero byte at the end, as the field checked here.
	answer := url.Values{}
	for _, name := range []string{"ns", "mode", "op_endpoint", "claimed_id", "identity", "return_to", "response_nonce", "assoc_handle", "signed", "sig"} {
		v, ok := q["openid."+name]
		if len(v) > 1 {
			return "", errors.New("a field is repeated")
		}
		if ok {
			answer["openid."+name] = v
		}
	}
	id := claimedID.FindStringSubmatch(answer.Get("openid.claimed_id"))
	switch {
	case answer.Get("openid.mode") != "id_res":
		return "", errors.New("the answer is not a confirmation")
	case answer.Get("openid.op_endpoint") != steamCommunity+openIDPath:
		return "", errors.New("the answer is not from Steam's address")
	case answer.Get("openid.return_to") != s.callback(state):
		return "", errors.New("the answer was meant for another address")
	case id == nil || answer.Get("openid.identity") != answer.Get("openid.claimed_id"):
		return "", errors.New("the answer names no single Steam account")
	}
	signed := strings.Split(answer.Get("openid.signed"), ",")
	for _, field := range []string{"claimed_id", "identity", "return_to", "response_nonce", "op_endpoint"} {
		if !slices.Contains(signed, field) {
			return "", errors.New("a field is not signed")
		}
	}
	const stamp = "2006-01-02T15:04:05Z" // a nonce is this and then anything
	nonce := answer.Get("openid.response_nonce")
	at, err := time.Parse(stamp, nonce[:min(len(nonce), len(stamp))])
	if err != nil || s.now().Sub(at).Abs() > 5*time.Minute {
		return "", errors.New("the answer is not from the last five minutes")
	}
	if !s.mayAsk() {
		return "", ErrBusy
	}
	answer.Set("openid.mode", "check_authentication")
	if err := s.ask(r.Context(), answer); err != nil {
		return "", err
	}
	if !s.firstUse(nonce) {
		return "", errors.New("the answer was used before")
	}
	return id[1], nil
}

// firstUse remembers a nonce for as long as its answer could pass the time check.
func (s *SignIn) firstUse(nonce string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.DeleteFunc(s.used, func(_ string, at time.Time) bool { return s.now().Sub(at) > 10*time.Minute })
	if _, ok := s.used[nonce]; ok {
		return false
	}
	s.used[nonce] = s.now()
	return true
}

// mayAsk allows two questions to Steam in any one second, across all visitors.
func (s *SignIn) mayAsk() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.now().Sub(s.asked[0]) < time.Second {
		return false
	}
	s.asked = [2]time.Time{s.asked[1], s.now()}
	return true
}

// A redirect is not followed: only Steam's fixed address may confirm an answer.
var steamClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// ask has Steam confirm that it made this answer.
func (s *SignIn) ask(ctx context.Context, answer url.Values) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.steam(), strings.NewReader(answer.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := steamClient.Do(req)
	if err != nil {
		return fmt.Errorf("Steam could not be asked: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if err != nil {
		return fmt.Errorf("Steam could not be asked: %w", err)
	}
	if resp.StatusCode != http.StatusOK || !slices.Contains(strings.Split(string(body), "\n"), "is_valid:true") {
		return fmt.Errorf("Steam did not confirm the answer (HTTP %d)", resp.StatusCode)
	}
	return nil
}

func (s *SignIn) steam() string {
	if s.BaseURL != "" {
		return s.BaseURL + openIDPath
	}
	return steamCommunity + openIDPath
}

func (s *SignIn) callback(state string) string {
	return s.publicURL + "/auth/callback?state=" + url.QueryEscape(state)
}

func (s *SignIn) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *SignIn) signedIn(steamID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accounts[steamID] != nil
}

// end drops the session with this token, if there is one, and returns whose it was.
func (s *SignIn) end(token string) (steamID string) {
	s.mu.Lock()
	e, ok := s.sessions[token]
	if !ok {
		s.mu.Unlock()
		return ""
	}
	steamID = s.recent.Remove(e).(*session).steamID
	delete(s.sessions, token)
	a := s.accounts[steamID]
	a.sessions--
	last := a.sessions == 0
	if last {
		delete(s.accounts, steamID)
	}
	s.mu.Unlock() // before calling the library, which calls signedIn under its own lock
	if last {
		s.library.forget(steamID)
	}
	return steamID
}

// surplus returns the token of the account's longest-idle session if it has more than its share.
func (s *SignIn) surplus(steamID string) (token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.accounts[steamID]; a == nil || a.sessions <= maxDevices {
		return ""
	}
	e := s.recent.Back()
	for e.Value.(*session).steamID != steamID {
		e = e.Prev()
	}
	return e.Value.(*session).token
}

// expire drops the sessions idle for too long, and the longest-idle ones past the limit.
// shortcut: it runs when a request comes in, so a site nobody visits keeps expired sessions in memory until the next one; add a timer if that matters.
func (s *SignIn) expire() {
	for {
		s.mu.Lock()
		token := ""
		if e := s.recent.Back(); e != nil {
			if ses := e.Value.(*session); s.recent.Len() > maxSessions || s.now().Sub(ses.used) >= maxIdle {
				token = ses.token
			}
		}
		s.mu.Unlock()
		if token == "" {
			return
		}
		s.end(token)
	}
}

func newToken() string {
	b := make([]byte, 32)
	rand.Read(b) // never fails: it ends the program instead
	return hex.EncodeToString(b)
}

// cookieName uses the prefix that makes browsers refuse the cookie from a subdomain
// or over plain http. It needs https, so a local try-out goes without.
func (s *SignIn) cookieName(what string) string {
	if s.HTTPS() {
		return "__Host-steam_points_shop-" + what
	}
	return "steam_points_shop-" + what
}

func (s *SignIn) cookie(r *http.Request, what string) string {
	c, err := r.Cookie(s.cookieName(what))
	if err != nil {
		return ""
	}
	return c.Value
}

func (s *SignIn) setCookie(w http.ResponseWriter, what, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: s.cookieName(what), Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: s.HTTPS(), SameSite: http.SameSiteLaxMode})
}
