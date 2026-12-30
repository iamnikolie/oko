package cmd

import (
	"strings"
	"testing"
)

func TestMergeResults(t *testing.T) {
	g := &searchPage{Results: []searchResult{
		{Title: "The 6 Best Ergonomic Keyboards of 2026", Shown: "https://www.rtings.com › ... › Best", Opaque: true, Ref: "e1"},
		{Title: "Only Google", URL: "https://a.example/x"},
	}}
	b := &searchPage{Results: []searchResult{
		{Title: "Only Bing", URL: "https://b.example/"},
		{Title: "The 6 Best Ergonomic Keyboards of 2026 - RTINGS.com", URL: "https://www.rtings.com/keyboard/reviews/best/ergonomic"},
		{Title: "Only Google", URL: "https://a.example/other"},
	}}
	r := mergeResults([]*searchPage{g, b}, []string{"google", "bing"}, 10).Results
	if len(r) != 4 {
		t.Fatalf("got %d results: %+v", len(r), r)
	}
	if strings.Join(r[0].Engines, "+") != "google+bing" || r[0].URL != "https://www.rtings.com/keyboard/reviews/best/ergonomic" || r[0].Opaque || r[0].Ref != "" {
		t.Errorf("the shared page is not first with its address: %+v", r[0])
	}
}
