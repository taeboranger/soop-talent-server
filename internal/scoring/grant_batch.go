package scoring

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sooptalent/server/internal/apperr"
	"github.com/sooptalent/server/internal/soop"
	"github.com/sooptalent/server/internal/store"
)

const MaxGrantRecipients = 500

var (
	grantIDPattern          = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,254}$`)
	grantInputPattern       = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,254}(\([0-9]+\))?$`)
	grantKeyPattern         = regexp.MustCompile(`^[A-Za-z0-9-]{16,64}$`)
	ErrGrantRequestConflict = errors.New("같은 지급 요청 번호로 다른 내용을 보낼 수 없습니다. 새 지급 요청을 시작해 주세요")
)

// ParseGrantRecipients accepts comma/newline-separated IDs, never nicknames or URLs.
// Normalize before deduplication so foo and foo(2) cannot receive twice.
func ParseGrantRecipients(input string) ([]string, error) {
	parts := strings.FieldsFunc(input, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' })
	ids := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if !grantInputPattern.MatchString(part) {
			return nil, apperr.New("아이디 형식을 확인해 주세요. SOOP 아이디를 쉼표로 구분해 입력하세요")
		}
		id := soop.NormalizeUserID(part)
		if !grantIDPattern.MatchString(id) {
			return nil, apperr.New("아이디 형식을 확인해 주세요. 닉네임이나 주소가 아닌 SOOP 아이디를 쉼표로 구분해 입력하세요")
		}
		key := strings.ToLower(id)
		if !seen[key] {
			ids = append(ids, id)
			seen[key] = true
		}
		if len(ids) > MaxGrantRecipients {
			return nil, apperr.Newf("한 번에 최대 %d명까지 지급할 수 있습니다", MaxGrantRecipients)
		}
	}
	if len(ids) == 0 {
		return nil, apperr.New("대상 아이디를 입력해 주세요")
	}
	return ids, nil
}

type BatchGrantResult struct {
	Count       int        `json:"count"`
	Amount      int        `json:"amount"`
	TotalAmount int64      `json:"totalAmount"`
	Replayed    bool       `json:"replayed"`
	Entries     []LogEntry `json:"entries"`
}

// GrantBatch is all-or-nothing and retry-safe, without changing existing single-
// award callers. The streamer row serializes retries; receipts live in point_events.
func GrantBatch(ctx context.Context, db *store.DB, bid, input string, amount int, reason, requestKey string) (*BatchGrantResult, error) {
	ids, err := ParseGrantRecipients(input)
	if err != nil {
		return nil, err
	}
	if !grantKeyPattern.MatchString(requestKey) {
		return nil, apperr.New("지급 요청 번호가 올바르지 않습니다")
	}
	if amount == 0 || int64(amount) < -2147483648 || int64(amount) > 2147483647 {
		return nil, apperr.New("0이 아닌 정수 금액을 입력해 주세요 (32비트 정수 범위)")
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > 200 {
		return nil, apperr.New("지급 사유를 1~200자로 입력해 주세요")
	}
	sort.Strings(ids)
	payload, _ := json.Marshal(struct {
		IDs    []string
		Amount int
		Reason string
	}{ids, amount, reason})
	hash := sha256.Sum256(payload)
	hashText := hex.EncodeToString(hash[:])
	meta, _ := json.Marshal(map[string]string{"requestHash": hashText, "batchId": requestKey})
	prefix := "manual-batch:" + requestKey + ":"
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var locked string
	if err = tx.QueryRow(ctx, `SELECT bid FROM streamers WHERE bid=$1 FOR UPDATE`, bid).Scan(&locked); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT id,user_id,kind,amount,reason,occurred_at,meta FROM point_events WHERE bid=$1 AND idem_key LIKE $2 ORDER BY id`, bid, prefix+"%")
	if err != nil {
		return nil, err
	}
	result := &BatchGrantResult{Amount: amount, TotalAmount: int64(amount) * int64(len(ids)), Entries: []LogEntry{}}
	for rows.Next() {
		var e LogEntry
		var raw []byte
		if err = rows.Scan(&e.ID, &e.UserID, &e.Kind, &e.Amount, &e.Reason, &e.OccurredAt, &raw); err != nil {
			rows.Close()
			return nil, err
		}
		var m struct {
			RequestHash string `json:"requestHash"`
		}
		if json.Unmarshal(raw, &m) != nil || m.RequestHash != hashText {
			rows.Close()
			return nil, ErrGrantRequestConflict
		}
		result.Entries = append(result.Entries, e)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(result.Entries) > 0 {
		if len(result.Entries) != len(ids) {
			return nil, ErrGrantRequestConflict
		}
		result.Count = len(result.Entries)
		result.Replayed = true
		return result, nil
	}
	now := time.Now()
	for i, id := range ids {
		r, err := tx.Exec(ctx, `INSERT INTO point_events (bid,user_id,kind,amount,occurred_at,idem_key,reason,meta) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, bid, id, KindManual, amount, now, fmt.Sprintf("%s%d", prefix, i), reason, meta)
		if err != nil {
			return nil, err
		}
		eventID, err := r.LastInsertId()
		if err != nil {
			return nil, err
		}
		result.Entries = append(result.Entries, LogEntry{ID: eventID, UserID: id, Kind: KindManual, Amount: amount, Reason: reason, OccurredAt: now})
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	result.Count = len(result.Entries)
	return result, nil
}
