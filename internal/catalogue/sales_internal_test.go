package catalogue

import "testing"

// A Steam Sale's Items only count as Steam-Issued once its app is on our list of Steam's apps.
func TestEverySteamSaleOnRecordIsOneOfSteamsOwnApps(t *testing.T) {
	if len(steamSales) < 6 {
		t.Fatalf("%d Steam Sales on record; lines are never removed", len(steamSales))
	}
	for _, s := range steamSales {
		if _, ok := steamApps[s.AppID]; s.AppID != 0 && !ok {
			t.Errorf("%s: app %d is missing from steam_apps.txt", s.Name, s.AppID)
		}
		if !s.Start.Before(s.End) {
			t.Errorf("%s: starts %s, ends %s", s.Name, s.Start, s.End)
		}
	}
}
