package catalogue

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// Refresher keeps the catalogue file in Dir fresh. Each refresh builds a new
// file; the web server only ever reads whichever file is current.
type Refresher struct {
	Dir    string
	Import func(ctx context.Context, path string) error // writes a complete file at path, or fails
	Every  time.Duration                                // zero means a day

	cur   atomic.Pointer[Store]
	stale bool          // the loaded file predates keyless game names, so Run replaces it at once
	grace time.Duration // how long a replaced file stays open for requests still reading it
}

func NewRefresher(dir string, imp func(ctx context.Context, path string) error) *Refresher {
	return &Refresher{Dir: dir, Import: imp, grace: time.Minute}
}

// Store returns the current catalogue, or nil before the first one exists.
func (r *Refresher) Store() *Store { return r.cur.Load() }

// Load opens the newest catalogue file in Dir, if any, and deletes leftovers.
func (r *Refresher) Load() {
	files, _ := filepath.Glob(filepath.Join(r.Dir, "catalogue-*.db*"))
	sort.Sort(sort.Reverse(sort.StringSlice(files))) // names carry their creation time
	for _, f := range files {
		if r.cur.Load() == nil && strings.HasSuffix(f, ".db") {
			if s, err := Open(f); err == nil {
				r.cur.Store(s)
				// older versions stored the bare app id when they had no name, and kept Steam's padding spaces
				s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM items WHERE game = CAST(appid AS TEXT) OR game != TRIM(game))`).Scan(&r.stale)
				continue
			} else {
				slog.Warn("dropping unusable catalogue file", "err", err)
			}
		}
		os.Remove(f)
	}
}

// Refresh imports a new catalogue and makes it current, but only if the import
// completes and holds at least half as many Items as the copy it would replace.
func (r *Refresher) Refresh(ctx context.Context) error {
	path := filepath.Join(r.Dir, fmt.Sprintf("catalogue-%019d.db", time.Now().UnixNano()))
	if err := r.Import(ctx, path); err != nil {
		return fmt.Errorf("catalogue refresh failed: %w", err)
	}
	fresh, err := Open(path)
	if err != nil {
		os.Remove(path)
		return fmt.Errorf("catalogue refresh failed: %w", err)
	}
	old := r.cur.Load()
	if old != nil && fresh.Items*2 < old.Items {
		fresh.Close()
		os.Remove(path)
		return fmt.Errorf("catalogue refresh rejected: it holds %d Items, the current copy holds %d", fresh.Items, old.Items)
	}
	r.cur.Store(fresh)
	r.stale = false
	if old != nil {
		retire := func() { old.Close(); os.Remove(old.path) }
		if r.grace > 0 {
			time.AfterFunc(r.grace, retire)
		} else {
			retire()
		}
	}
	return nil
}

// Run refreshes whenever the current copy is missing, older than Every or
// lacking game names, until ctx ends. It looks at the clock every minute instead of sleeping a day, so a PC
// that was asleep catches up. A failed refresh is retried after three hours.
func (r *Refresher) Run(ctx context.Context) {
	every := cmp.Or(r.Every, 24*time.Hour)
	var retryAt time.Time
	for {
		if s := r.Store(); (s == nil || r.stale || time.Since(s.Updated) >= every) && time.Now().After(retryAt) {
			if err := r.Refresh(ctx); err != nil {
				slog.Error(err.Error())
				retryAt = time.Now().Add(3 * time.Hour)
			} else {
				slog.Info("catalogue refreshed", "items", r.Store().Items)
			}
		}
		if sleep(ctx, time.Minute) != nil {
			return
		}
	}
}

// Close closes the current catalogue file.
func (r *Refresher) Close() {
	if s := r.cur.Swap(nil); s != nil {
		s.Close()
	}
}
