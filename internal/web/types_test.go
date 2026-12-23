package web

import (
	"strings"
	"testing"

	"steam_points_shop/internal/catalogue"
)

func TestItemTypeCountsHaveThousandsSeparators(t *testing.T) {
	var p pageData
	p.types(view{}, map[string]int{"Emoticon": 84826})
	var page strings.Builder
	if err := tmpl.ExecuteTemplate(&page, "page", p); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), `<span>Emoticon</span><span class="dim small">84,826</span>`) {
		t.Error("the Emoticon count should read 84,826")
	}
}

func TestAnItemThatCostsNothingReadsFree(t *testing.T) {
	c := newCard(catalogue.Item{Title: "Gift", Game: "Hades", Type: "Emoticon"}, view{}, false)
	if c.Cost != "Free" || !strings.Contains(c.Label, ", Free.") {
		t.Errorf("cost %q, label %q", c.Cost, c.Label)
	}
}

func TestAnItemWithoutANameStillHasAReadableCard(t *testing.T) {
	c := newCard(catalogue.Item{Game: "Griftlands", Type: "Animated Sticker", Cost: 1000}, view{}, false)
	if c.Title != "Unnamed Animated Sticker" || c.LeadTitle != c.Title || !strings.HasPrefix(c.Label, c.Title+", Griftlands") {
		t.Errorf("title %q, picture %q, label %q", c.Title, c.LeadTitle, c.Label)
	}
}
