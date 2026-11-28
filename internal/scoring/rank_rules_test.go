package scoring

import (
	"encoding/json"
	"testing"
)

func TestRankRulesLegacyAndCustom(t *testing.T) {
	for _, top := range []int{0, 1, 50, 100, 150, 100000} {
		r := DefaultRules().Rank
		r.TopPoints = top
		for rank := 1; rank <= 100; rank++ {
			want := (top*(101-rank) + 99) / 100
			if got := r.RankPoints(rank); got != want {
				t.Fatalf("top=%d rank=%d: %d != %d", top, rank, got, want)
			}
		}
	}
	step := 5
	r := DefaultRules().Rank
	r.DecreasePerRank = &step
	r.MaxRank = 20
	for _, tc := range []struct{ rank, want int }{{-1, 0}, {0, 0}, {1, 100}, {2, 95}, {10, 55}, {20, 5}, {21, 0}, {100, 0}, {101, 0}} {
		if got := r.RankPoints(tc.rank); got != tc.want {
			t.Errorf("rank=%d: got%d want%d", tc.rank, got, tc.want)
		}
	}
	step = 0
	if r.RankPoints(20) != 100 || r.RankPoints(21) != 0 {
		t.Fatal("flat/cutoff")
	}
	r.MaxRank = 0
	if r.RankPoints(1) != 0 {
		t.Fatal("disabled")
	}
	r.MaxRank = 100
	step = 10
	if r.RankPoints(11) != 0 || r.RankPoints(100) != 0 {
		t.Fatal("negative grant")
	}
	r.DecreasePerRank = nil
	r.MaxRank = 20
	if r.RankPoints(20) != 81 || r.RankPoints(21) != 0 {
		t.Fatal("cutoff must not rescale old curve")
	}
	old := DefaultRules()
	if err := json.Unmarshal([]byte(`{"rank":{"topPoints":200,"enableWatch":true}}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.Rank.MaxRank != 100 || old.Rank.DecreasePerRank != nil || old.Rank.RankPoints(100) != 2 {
		t.Fatal("legacy JSON changed")
	}
	if err := json.Unmarshal([]byte(`{"rank":{"decreasePerRank":0,"maxRank":10}}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.Rank.DecreasePerRank == nil || old.Rank.RankPoints(10) != 200 || old.Rank.RankPoints(11) != 0 {
		t.Fatal("explicit zero lost")
	}
	for _, raw := range []string{`{"topPoints":-1,"maxRank":100}`, `{"topPoints":10,"maxRank":101}`, `{"topPoints":10,"maxRank":-1}`, `{"topPoints":10,"maxRank":10,"decreasePerRank":-1}`, `{"topPoints":2147483648,"maxRank":10}`} {
		var bad RankRules
		if err := json.Unmarshal([]byte(raw), &bad); err != nil {
			t.Fatal(err)
		}
		if bad.Validate() == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
