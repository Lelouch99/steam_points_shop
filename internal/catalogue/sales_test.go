package catalogue_test

import (
	"testing"
	"time"

	"steam_points_shop/internal/catalogue"
)

func TestLastSteamSaleIsTheLatestThatHasEnded(t *testing.T) {
	pacific, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	at := func(y int, m time.Month, d, h, min int) time.Time { return time.Date(y, m, d, h, min, 0, 0, pacific) }
	for _, c := range []struct {
		now  time.Time
		want string
	}{
		{at(2026, 3, 26, 9, 59), ""}, // no sale on record has ended yet
		{at(2026, 3, 26, 10, 0), "Spring Sale 2026"},
		{at(2026, 12, 23, 12, 0), "Autumn Sale 2026"}, // the Winter Sale is still running
		{at(2027, 1, 4, 9, 59), "Autumn Sale 2026"},
		{at(2027, 1, 4, 10, 0), "Winter Sale 2026"},  // the instant it ends
		{at(2027, 3, 20, 12, 0), "Winter Sale 2026"}, // Spring Sale 2027 is on record but has not ended
	} {
		sale, ok := catalogue.LastSteamSale(c.now)
		if sale.Name != c.want || ok != (c.want != "") {
			t.Errorf("%s: got %q (%v), want %q", c.now.Format("2 Jan 2006 15:04"), sale.Name, ok, c.want)
		}
	}
	// 10am Pacific on 8 October 2026 is 17:00 UTC: summer time, unlike the January end
	if sale, _ := catalogue.LastSteamSale(at(2026, 12, 23, 12, 0)); !sale.End.Equal(time.Date(2026, 10, 8, 17, 0, 0, 0, time.UTC)) {
		t.Errorf("Autumn Sale 2026 ends %s", sale.End.UTC())
	}
}
