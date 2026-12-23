// Package steamtest is a fake Steam Web API for tests. It replays recorded
// catalogue pages and app names (testdata, recorded 2026-12-22) and serves canned
// answers for the keyed endpoints, which cannot be recorded without a key. It also
// plays the sign-in page behind Sign in through Steam.
package steamtest

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
)

//go:embed testdata
var recorded embed.FS

// Key is the only API key the fake accepts.
const Key = "TESTKEY"

// Names is what the fake's keyed app list knows.
var Names = map[int64]string{440: "Team Fortress 2", 730: "Counter-Strike 2", 1145360: "Hades"}

type Fake struct {
	URL string

	mu         sync.Mutex
	Pages      fs.FS             // catalogue pages named {direct|all}-{cursor}.json
	FailCursor string            // this catalogue cursor always answers HTTP 500
	NamesDown  bool              // the keyless name lookup answers HTTP 500
	RateLimit  int               // this many catalogue requests answer HTTP 429 first
	Owned      map[string]string // steam id to the JSON body of GetOwnedGames
	Vanity     map[string]string // vanity name to steam id
	Hits       map[string]int    // requests seen, by path

	SignedIn   string // steam id of whoever opens the sign-in page
	ConfirmAll bool   // confirm any sign-in answer, real or not: what is left is the site's own checks
	Moved      bool   // the sign-in endpoint redirects questions to an address that confirms anything
	issued     map[string]bool
}

func New(t testing.TB) *Fake {
	pages, _ := fs.Sub(recorded, "testdata")
	f := &Fake{Pages: pages, Owned: map[string]string{}, Vanity: map[string]string{}, Hits: map[string]int{}, issued: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	f.URL = srv.URL
	return f
}

// Set changes the fake's behaviour safely while it is serving.
func (f *Fake) Set(change func(*Fake)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func (f *Fake) HitCount(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Hits[path]
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Hits[r.URL.Path]++
	q := r.URL.Query()
	keyed := q.Get("key") == Key
	switch r.URL.Path {
	case "/ILoyaltyRewardsService/QueryRewardItems/v1/":
		cursor := q.Get("cursor")
		if cursor == "" {
			cursor = "start"
		}
		if f.RateLimit > 0 {
			f.RateLimit--
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if cursor == f.FailCursor {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		crawl := "direct"
		if q.Get("include_direct_purchase_disabled") == "true" {
			crawl = "all"
		}
		body, err := fs.ReadFile(f.Pages, crawl+"-"+cursor+".json")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Write(body)
	case "/ICommunityService/GetApps/v1/":
		if f.NamesDown {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var page struct {
			Response struct {
				Apps []map[string]any `json:"apps"`
			} `json:"response"`
		}
		body, _ := recorded.ReadFile("testdata/apps.json")
		json.Unmarshal(body, &page)
		known := map[string]map[string]any{}
		for _, a := range page.Response.Apps {
			known[fmt.Sprintf("%.0f", a["appid"])] = a
		}
		page.Response.Apps = nil
		for i := 0; q.Has(fmt.Sprintf("appids[%d]", i)); i++ {
			if a, ok := known[q.Get(fmt.Sprintf("appids[%d]", i))]; ok {
				page.Response.Apps = append(page.Response.Apps, a)
			}
		}
		json.NewEncoder(w).Encode(page)
	case "/IStoreService/GetAppList/v1/":
		if !keyed {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var apps []string
		for id, name := range Names {
			apps = append(apps, fmt.Sprintf(`{"appid":%d,"name":%q}`, id, name))
		}
		fmt.Fprintf(w, `{"response":{"apps":[%s]}}`, strings.Join(apps, ","))
	case "/IPlayerService/GetOwnedGames/v1/":
		body, ok := f.Owned[q.Get("steamid")]
		if !keyed || !ok {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fmt.Fprint(w, body)
	case "/ISteamUser/ResolveVanityURL/v1/":
		if !keyed {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if id, ok := f.Vanity[q.Get("vanityurl")]; ok {
			fmt.Fprintf(w, `{"response":{"steamid":%q,"success":1}}`, id)
		} else {
			fmt.Fprint(w, `{"response":{"success":42,"message":"No match"}}`)
		}
	case "/elsewhere":
		fmt.Fprint(w, "is_valid:true\n")
	case "/openid/login":
		f.openID(w, r)
	default:
		http.NotFound(w, r)
	}
}

// openID plays both halves of Steam's OpenID endpoint. The answers name the real
// Steam addresses, as Steam's do, whatever address the fake itself has.
func (f *Fake) openID(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	switch {
	case r.Method == http.MethodGet && r.Form.Get("openid.mode") == "checkid_setup":
		back, err := url.Parse(r.Form.Get("openid.return_to"))
		if err != nil || !strings.HasPrefix(back.String(), r.Form.Get("openid.realm")) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		id := "https://steamcommunity.com/openid/id/" + f.SignedIn
		answer := url.Values{
			"openid.ns":             {"http://specs.openid.net/auth/2.0"},
			"openid.mode":           {"id_res"},
			"openid.op_endpoint":    {"https://steamcommunity.com/openid/login"},
			"openid.claimed_id":     {id},
			"openid.identity":       {id},
			"openid.return_to":      {back.String()},
			"openid.response_nonce": {time.Now().UTC().Format(time.RFC3339) + fmt.Sprint(len(f.issued))},
			"openid.assoc_handle":   {"1234567890"},
			"openid.signed":         {"signed,op_endpoint,claimed_id,identity,return_to,response_nonce,assoc_handle"},
			"openid.sig":            {"c2lnbmF0dXJl"},
		}
		f.issued[answer.Encode()] = true
		q := back.Query()
		for k, v := range answer {
			q[k] = v
		}
		back.RawQuery = q.Encode()
		http.Redirect(w, r, back.String(), http.StatusFound)
	case r.Method == http.MethodPost && r.PostForm.Get("openid.mode") == "check_authentication":
		if f.Moved {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		// How Steam reads field names is not known, so this reads them loosely, as PHP
		// may: a name ends at a zero byte, and the last of two equal names counts.
		read := url.Values{}
		for _, name := range slices.Sorted(maps.Keys(r.PostForm)) {
			short, _, _ := strings.Cut(name, "\x00")
			read[short] = r.PostForm[name]
		}
		read.Set("openid.mode", "id_res")
		answer := read.Encode()
		fmt.Fprintf(w, "ns:http://specs.openid.net/auth/2.0\nis_valid:%t\n", f.ConfirmAll || f.issued[answer])
		f.issued[answer] = false // Steam confirms an answer once
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

// Synthetic makes catalogue pages holding n Backgrounds-shaped definitions of
// the given community item class, for app 440, all directly redeemable.
func Synthetic(n, class int) fs.FS {
	var defs []string
	for i := 1; i <= n; i++ {
		defs = append(defs, fmt.Sprintf(`{"appid":440,"defid":%d,"type":1,"community_item_class":%d,"point_cost":"500","community_item_data":{"item_title":"Synthetic %d","item_image_large":"x.jpg"}}`, i, class, i))
	}
	first := fmt.Sprintf(`{"response":{"total_count":%d,"count":%d,"next_cursor":"end","definitions":[%s]}}`, n, n, strings.Join(defs, ","))
	end := fmt.Sprintf(`{"response":{"total_count":%d,"count":0,"next_cursor":"end"}}`, n)
	return fstest.MapFS{
		"direct-start.json": {Data: []byte(first)}, "direct-end.json": {Data: []byte(end)},
		"all-start.json": {Data: []byte(first)}, "all-end.json": {Data: []byte(end)},
	}
}
