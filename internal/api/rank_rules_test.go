package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sooptalent/server/internal/auth"
	"github.com/sooptalent/server/internal/scoring"
	"github.com/sooptalent/server/internal/store"
)

func TestRankSettingsAPI(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL 미설정")
	}
	ctx := context.Background()
	st, err := store.Open(ctx, dsn, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err = st.Migrate(ctx, "../../migrations"); err != nil {
		t.Fatal(err)
	}
	bid := fmt.Sprintf("rank_api_%d", time.Now().UnixNano())
	token, account, err := auth.LoginWithVerifiedSOOP(ctx, st.Pool, bid, "rank test", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = st.EnsureStreamer(ctx, bid, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = st.Pool.Exec(ctx, `INSERT INTO streamer_claims (account_id,bid,status) VALUES ($1,$2,'approved')`, account.ID, bid); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		st.Pool.Exec(ctx, `DELETE FROM scoring_rules WHERE bid=$1`, bid)
		st.Pool.Exec(ctx, `DELETE FROM point_events WHERE bid=$1`, bid)
		st.Pool.Exec(ctx, `DELETE FROM streamers WHERE bid=$1`, bid)
		st.Pool.Exec(ctx, `DELETE FROM accounts WHERE id=$1`, account.ID)
	})
	h := (&Server{Store: st, Log: slog.Default(), Streamer: &fakeStreamer{}}).Routes()
	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	read := func() scoring.Rules {
		t.Helper()
		r := request("GET", "/api/rules", "")
		if r.Code != 200 {
			t.Fatal(r.Body.String())
		}
		var out scoring.Rules
		if e := json.Unmarshal(r.Body.Bytes(), &out); e != nil {
			t.Fatal(e)
		}
		return out
	}
	put := func(body string, want int) {
		t.Helper()
		if r := request("PUT", "/api/rules", body); r.Code != want {
			t.Fatalf("PUT %s -> %d %s", body, r.Code, r.Body.String())
		}
	}
	// Simulate a legacy JSON document without either new field.
	if _, err = st.Pool.Exec(ctx, "INSERT INTO scoring_rules (bid,`key`,value) VALUES ($1,$2,$3)", bid, "rules", `{"rank":{"topPoints":200,"enableWatch":true,"enableChat":true}}`); err != nil {
		t.Fatal(err)
	}
	r := read()
	if r.Rank.MaxRank != 100 || r.Rank.DecreasePerRank != 1 || r.Rank.RankPoints(100) != 101 {
		t.Fatalf("legacy: %+v", r.Rank)
	}
	put(`{"rank":{"topPoints":100,"maxRank":20,"decreasePerRank":5}}`, 200)
	r = read()
	if r.Rank.RankPoints(20) != 5 || r.Rank.RankPoints(21) != 0 || r.Chat.Points != 2 {
		t.Fatalf("custom: %+v", r)
	}
	for _, kind := range []string{"watch", "chat"} {
		body := fmt.Sprintf(`{"batches":[{"date":"2026-11-27","kind":"%s","rows":[{"rank":1,"userId":"rankone"},{"rank":20,"userId":"ranktwenty"},{"rank":21,"userId":"outside"}]}]}`, kind)
		if res := request("POST", "/api/rank/ingest", body); res.Code != 200 || !strings.Contains(res.Body.String(), `"awarded":2`) {
			t.Fatalf("ingest: %s", res.Body.String())
		}
	}
	put(`{"rank":{"topPoints":200}}`, 200) // Old extension omits new fields.
	r = read()
	if r.Rank.MaxRank != 20 || r.Rank.DecreasePerRank != 5 {
		t.Fatalf("old client reset settings: %+v", r.Rank)
	}
	var sum, count int
	if err = st.Pool.QueryRow(ctx, `SELECT SUM(amount),COUNT(*) FROM point_events WHERE bid=$1`, bid).Scan(&sum, &count); err != nil || sum != 210 || count != 4 {
		t.Fatalf("history changed: sum=%d count=%d %v", sum, count, err)
	}
	put(`{"rank":{"decreasePerRank":0,"maxRank":2}}`, 200)
	if r = read(); r.Rank.RankPoints(2) != 200 || r.Rank.RankPoints(3) != 0 {
		t.Fatal("flat/cutoff")
	}
	put(`{"rank":{"maxRank":0}}`, 200)
	if read().Rank.RankPoints(1) != 0 {
		t.Fatal("disable")
	}
	for _, bad := range []string{`{"rank":{"maxRank":101}}`, `{"rank":{"maxRank":-1}}`, `{"rank":{"maxRank":1.5}}`, `{"rank":{"decreasePerRank":-1}}`, `{"rank":{"decreasePerRank":1.5}}`} {
		put(bad, 400)
	}
	if read().Rank.MaxRank != 0 {
		t.Fatal("invalid request overwrote rules")
	}
	put(`{"rank":{"decreasePerRank":null,"maxRank":100}}`, 200)
	if read().Rank.DecreasePerRank != 0 {
		t.Fatal("legacy null should preserve the existing decrement")
	}
	if res := request("POST", "/api/rules/reset", ""); res.Code != http.StatusOK {
		t.Fatal(res.Body.String())
	}
	r = read()
	if r.Rank.MaxRank != 100 || r.Rank.TopPoints != 100 || r.Rank.DecreasePerRank != 1 {
		t.Fatal("reset")
	}
}
