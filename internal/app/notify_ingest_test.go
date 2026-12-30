package app

import (
	"testing"

	"strm-gen/internal/wishlist"
)

func TestIsPrivateIngestTarget(t *testing.T) {
	cases := []struct {
		name string
		item wishlist.WishItem
		want bool
	}{
		{"xxx task id", wishlist.WishItem{TargetTaskID: "xxx", TargetPath: "/115/Xxx", TargetLabel: "Xxx (/115/Xxx)"}, true},
		{"xxxx subdir", wishlist.WishItem{TargetTaskID: "custom", TargetPath: "/115/xxxx/sub"}, true},
		{"movie", wishlist.WishItem{TargetTaskID: "movie", TargetPath: "/115/Movie", TargetLabel: "电影 (Movie) (/115/Movie)"}, false},
		{"tv", wishlist.WishItem{TargetTaskID: "tv-series", TargetPath: "/115/TVSeries/Fallout.S02"}, false},
	}
	for _, tc := range cases {
		if got := isPrivateIngestTarget(tc.item); got != tc.want {
			t.Errorf("%s: isPrivateIngestTarget = %v, want %v", tc.name, got, tc.want)
		}
	}
}
