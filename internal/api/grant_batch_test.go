package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sooptalent/server/internal/auth"
	"github.com/sooptalent/server/internal/scoring"
	"github.com/sooptalent/server/internal/soop"
	"github.com/sooptalent/server/internal/store"
)

type grantTransport func(*http.Request) (*http.Response, error)

func (f grantTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGrantBatchAPI(t *testing.T) {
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
	create := func(suffix string, approved bool) (string, string) {
		bid := fmt.Sprintf("batch_api_%d_%s", time.Now().UnixNano(), suffix)
		token, acct, e := auth.LoginWithVerifiedSOOP(ctx, st.Pool, bid, "nickname", "")
		if e != nil {
			t.Fatal(e)
		}
		if approved {
			if e := st.EnsureStreamer(ctx, bid, ""); e != nil {
				t.Fatal(e)
			}
			if _, e := st.Pool.Exec(ctx, `INSERT INTO streamer_claims (account_id,bid,status) VALUES ($1,$2,'approved')`, acct.ID, bid); e != nil {
				t.Fatal(e)
			}
		}
		t.Cleanup(func() {
			st.Pool.Exec(ctx, `DELETE FROM point_events WHERE bid=$1`, bid)
			st.Pool.Exec(ctx, `DELETE FROM streamer_reward_units WHERE bid=$1`, bid)
			st.Pool.Exec(ctx, `DELETE FROM streamers WHERE bid=$1`, bid)
			st.Pool.Exec(ctx, `DELETE FROM accounts WHERE id=$1`, acct.ID)
		})
		return token, bid
	}
	a, bidA := create("a", true)
	_, bidB := create("b", true)
	viewer, _ := create("v", false)
	if _, err := st.SetRewardUnit(ctx, bidA, "코인"); err != nil {
		t.Fatal(err)
	}
	lastPath := ""
	s := &Server{Store: st, Log: slog.Default(), Streamer: &fakeStreamer{}, SoopAPI: &soop.Client{HTTP: &http.Client{Transport: grantTransport(func(r *http.Request) (*http.Response, error) {
		lastPath = r.URL.Path
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`[{"userId":"viewer1"},{"userId":"viewer2"}]`))}, nil
	})}}}
	h := s.Routes()
	request := func(token, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	body := `{"userIds":"viewer2,viewer1,viewer1(2)","amount":25,"reason":"event","requestKey":"api-batch-request-123456","bid":"` + bidB + `"}`
	for _, tc := range []struct {
		token, method, path, body string
		want                      int
	}{
		{"", "POST", "/api/points/grant-batch", body, 401},
		{viewer, "POST", "/api/points/grant-batch", body, 403},
		{a, "POST", "/api/points/grant-batch", `{"userIds":"-1","amount":1,"reason":"test","requestKey":"api-batch-invalid-123456"}`, 400},
		{a, "GET", "/api/points/grant-audience?source=bad", "", 400},
		{a, "GET", "/api/points/grant-audience?source=monthly&month=2026-13", "", 400},
		{a, "GET", "/api/points/grant-audience?source=monthly&month=2099-01", "", 400},
		{viewer, "GET", "/api/points/grant-audience?source=topfans", "", 403},
		{"", "GET", "/api/points/grant-audience?source=topfans", "", 401},
	} {
		if r := request(tc.token, tc.method, tc.path, tc.body); r.Code != tc.want {
			t.Fatalf("%s: %d want%d %s", tc.path, r.Code, tc.want, r.Body.String())
		}
	}
	for i := 0; i < 2; i++ {
		r := request(a, "POST", "/api/points/grant-batch", body)
		var result scoring.BatchGrantResult
		if r.Code != 200 {
			t.Fatal(r.Body.String())
		}
		if err := json.Unmarshal(r.Body.Bytes(), &result); err != nil || result.Count != 2 || result.TotalAmount != 50 || result.Replayed != (i == 1) || !strings.Contains(result.Entries[0].Line, "코인") {
			t.Fatalf("result: %s %v", r.Body.String(), err)
		}
	}
	if r := request(a, "POST", "/api/points/grant-batch", strings.Replace(body, `"amount":25`, `"amount":26`, 1)); r.Code != 409 {
		t.Fatalf("conflict: %d %s", r.Code, r.Body.String())
	}
	var n int
	if err := st.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM point_events WHERE bid=$1`, bidB).Scan(&n); err != nil || n != 0 {
		t.Fatalf("cross-tenant award: %d %v", n, err)
	}
	r := request(a, "GET", "/api/points/grant-audience?source=topfans&bid="+bidB, "")
	if r.Code != 200 || !strings.Contains(lastPath, "/"+bidA+"/") || !strings.Contains(r.Body.String(), "전체 회원 명단이 아닙니다") {
		t.Fatalf("audience isolation: %s %s", lastPath, r.Body.String())
	}
	legacy := request(a, "POST", "/api/points/grant", `{"userId":"legacyviewer","amount":1,"reason":"compat"}`)
	if legacy.Code != 200 || !strings.Contains(legacy.Body.String(), `"userId":"legacyviewer"`) {
		t.Fatal("legacy grant broken: " + legacy.Body.String())
	}
}
