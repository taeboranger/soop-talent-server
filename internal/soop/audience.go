package soop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
)

// These are the public station UI's endpoints, not the approved OAuth API.
// They return public ranking lists, not the streamer's complete private members.
const channelAudienceURL = "https://api-channel.sooplive.com/v1.1/channel/"

var audienceMonth = regexp.MustCompile(`^20[0-9]{2}(0[1-9]|1[0-2])$`)

type AudienceList struct {
	Source  string   `json:"source"`
	Month   string   `json:"month,omitempty"`
	UserIDs []string `json:"userIds"`
	Scope   string   `json:"scope"`
}

func (c *Client) Audience(ctx context.Context, bid, source, month string) (*AudienceList, error) {
	var path string
	switch source {
	case "topfans":
		path = "topfans/detail"
	case "monthly":
		if !audienceMonth.MatchString(month) {
			return nil, fmt.Errorf("조회 월이 올바르지 않습니다")
		}
		path = "topfans/monthly?statYm=" + month
	case "subscribers":
		path = "subscribe-acc/detail"
	default:
		return nil, fmt.Errorf("지원하지 않는 목록입니다")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, channelAudienceURL+url.PathEscape(bid)+"/"+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("SOOP 목록 조회 실패 (HTTP %d)", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyLen+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxBodyLen {
		return nil, fmt.Errorf("SOOP 목록 응답이 너무 큽니다")
	}
	body = bytes.TrimSpace(body)
	type member struct {
		UserID string `json:"userId"`
	}
	var members []member
	if source == "monthly" {
		var data struct {
			StatYm  string          `json:"statYm"`
			Topfans json.RawMessage `json:"topfans"`
		}
		if json.Unmarshal(body, &data) != nil || data.StatYm != month || len(data.Topfans) == 0 {
			return nil, fmt.Errorf("SOOP 월별 목록 형식이 변경되었습니다")
		}
		body = bytes.TrimSpace(data.Topfans)
	}
	if len(body) == 0 || body[0] != '[' || json.Unmarshal(body, &members) != nil {
		return nil, fmt.Errorf("SOOP 목록 형식이 변경되었습니다")
	}
	out := &AudienceList{Source: source, UserIDs: []string{}, Scope: "SOOP 방송국에 공개되는 상위 목록입니다. 전체 회원 명단이 아닙니다."}
	if source == "monthly" {
		out.Month = month
	}
	seen := map[string]bool{}
	for _, m := range members {
		if m.UserID == "" || !IsUserID(m.UserID) {
			return nil, fmt.Errorf("SOOP 목록에 올바른 아이디가 없습니다")
		}
		if !seen[m.UserID] {
			out.UserIDs = append(out.UserIDs, m.UserID)
			seen[m.UserID] = true
		}
	}
	return out, nil
}
