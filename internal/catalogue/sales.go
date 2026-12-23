package catalogue

import (
	_ "embed"
	"fmt"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // the container has no time zone files
)

//go:embed steam_sales.txt
var steamSalesFile string

// SteamSale is one Steam Sale on record.
type SteamSale struct {
	AppID      int64 // zero until Steam issues its app
	Name       string
	Start, End time.Time
}

var steamSales = func() []SteamSale {
	sales, err := parseSales(steamSalesFile)
	if err != nil {
		panic("steam_sales.txt: " + err.Error()) // our own embedded file; any test run catches it
	}
	return sales
}()

func parseSales(file string) ([]SteamSale, error) {
	pacific, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		return nil, err
	}
	var sales []SteamSale
	for _, line := range strings.Split(file, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.SplitN(line, " ", 4)
		if len(f) != 4 {
			return nil, fmt.Errorf("%q: want app id, start, end and name", line)
		}
		s := SteamSale{Name: strings.TrimSpace(f[3])}
		if f[0] != "-" {
			if s.AppID, err = strconv.ParseInt(f[0], 10, 64); err != nil {
				return nil, fmt.Errorf("%q: %w", line, err)
			}
		}
		for i, at := range []*time.Time{&s.Start, &s.End} {
			// Steam Sales open and close at 10am Pacific
			if *at, err = time.ParseInLocation("2006-01-02 15", f[1+i]+" 10", pacific); err != nil {
				return nil, fmt.Errorf("%q: %w", line, err)
			}
		}
		sales = append(sales, s)
	}
	return sales, nil
}

// LastSteamSale is the Steam Sale that ended most recently before now, if any has.
// Items Steam added after its end are New Items.
func LastSteamSale(now time.Time) (last SteamSale, ok bool) {
	for _, s := range steamSales {
		if !s.End.After(now) && (!ok || s.End.After(last.End)) {
			last, ok = s, true
		}
	}
	return
}
