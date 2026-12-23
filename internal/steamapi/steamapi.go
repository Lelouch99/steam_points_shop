// Package steamapi makes GET requests to Steam's Web API.
package steamapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const Base = "https://api.steampowered.com"

var defaultClient = &http.Client{Timeout: 60 * time.Second}

// StatusError is any answer from Steam other than HTTP 200.
type StatusError struct {
	Code       int
	RetryAfter time.Duration // zero when Steam did not say
}

func (e *StatusError) Error() string { return fmt.Sprintf("Steam answered HTTP %d", e.Code) }

// Get fetches base+path with query q and decodes the JSON answer into v.
// Its errors never contain the request address, because q may carry the API key.
func Get(ctx context.Context, c *http.Client, base, path string, q url.Values, v any) error {
	if c == nil {
		c = defaultClient
	}
	if base == "" {
		base = Base
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path+"?"+q.Encode(), nil)
	if err != nil {
		return fmt.Errorf("steam %s: bad request address", path)
	}
	resp, err := c.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // drop the address
		}
		return fmt.Errorf("steam %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		secs, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return fmt.Errorf("steam %s: %w", path, &StatusError{resp.StatusCode, time.Duration(secs) * time.Second})
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(v); err != nil {
		return fmt.Errorf("steam %s: unreadable answer: %w", path, err)
	}
	return nil
}
