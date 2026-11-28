package scoring

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sooptalent/server/internal/store"
)

func TestParseGrantRecipients(t *testing.T) {
	ids, err := ParseGrantRecipients("first, second\nfirst(2), FIRST, 243000,, third\r\n")
	if err != nil || strings.Join(ids, ",") != "first,second,243000,third" {
		t.Fatalf("%v %v", ids, err)
	}
	for _, bad := range []string{"", ",\n,", "nickname space", "-1", "https://example.com", "<b>", "first(2)evil", "a|b", "한글별명", "a(b)"} {
		if _, err := ParseGrantRecipients(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	var many []string
	for i := 0; i <= MaxGrantRecipients; i++ {
		many = append(many, fmt.Sprintf("user%d", i))
	}
	if _, err := ParseGrantRecipients(strings.Join(many, ",")); err == nil {
		t.Fatal("limit bypassed")
	}
}

func TestGrantBatchDB(t *testing.T) {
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
	bid := fmt.Sprintf("batch_%d", time.Now().UnixNano())
	other := bid + "_other"
	for _, id := range []string{bid, other} {
		if err := st.EnsureStreamer(ctx, id, ""); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, id := range []string{bid, other} {
			st.Pool.Exec(ctx, `DELETE FROM point_events WHERE bid=$1`, id)
			st.Pool.Exec(ctx, `DELETE FROM streamers WHERE bid=$1`, id)
		}
	})
	key := "batch-request-concurrent-123456"
	var wg sync.WaitGroup
	results := make(chan *BatchGrantResult, 2)
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, e := GrantBatch(ctx, st.Pool, bid, "two,one,one(2)", 50, "event", key)
			if e != nil {
				errs <- e
			} else {
				results <- r
			}
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	replays := 0
	for r := range results {
		if r.Count != 2 || r.TotalAmount != 100 {
			t.Fatalf("%+v", r)
		}
		if r.Replayed {
			replays++
		}
	}
	if replays != 1 {
		t.Fatalf("replays=%d", replays)
	}
	if _, err = GrantBatch(ctx, st.Pool, bid, "one,two", 51, "event", key); !errors.Is(err, ErrGrantRequestConflict) {
		t.Fatalf("conflict: %v", err)
	}
	if _, err = GrantBatch(ctx, st.Pool, other, "one,two", 50, "event", key); err != nil {
		t.Fatal(err)
	}
	if _, err = GrantBatch(ctx, st.Pool, bid, "one,two", -10, "recover", "batch-request-recover-123456"); err != nil {
		t.Fatal(err)
	}
	var total int64
	var count int
	if err = st.Pool.QueryRow(ctx, `SELECT SUM(amount),COUNT(*) FROM point_events WHERE bid=$1`, bid).Scan(&total, &count); err != nil || total != 80 || count != 4 {
		t.Fatalf("total=%d count=%d err=%v", total, count, err)
	}
	for _, amount := range []int{0, 2147483648} {
		if _, err := GrantBatch(ctx, st.Pool, bid, "one", amount, "reason", "batch-request-invalid-123456"); err == nil {
			t.Fatal("invalid amount")
		}
	}
	trigger := fmt.Sprintf("batch_fail_%d", time.Now().UnixNano())
	query := fmt.Sprintf("CREATE TRIGGER %s BEFORE INSERT ON point_events FOR EACH ROW BEGIN IF NEW.bid='%s' AND NEW.user_id='zzfail' THEN SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='test batch rollback'; END IF; END", trigger, bid)
	if _, err = st.Pool.Exec(ctx, query); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Pool.Exec(ctx, "DROP TRIGGER "+trigger) })
	if _, err = GrantBatch(ctx, st.Pool, bid, "aanew,zzfail", 5, "rollback", "batch-request-rollback-123456"); err == nil {
		t.Fatal("expected insert failure")
	}
	if err = st.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM point_events WHERE bid=$1 AND user_id='aanew'`, bid).Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial award committed: %d %v", count, err)
	}
}
