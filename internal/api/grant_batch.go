package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/sooptalent/server/internal/scoring"
	"github.com/sooptalent/server/internal/soop"
)

func (s *Server) handleGrantBatch(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		UserIDs    string `json:"userIds"`
		Amount     int    `json:"amount"`
		Reason     string `json:"reason"`
		RequestKey string `json:"requestKey"`
	}
	if err := decodeLimit(w, r, &req, 256<<10); err != nil {
		return err
	}
	unit, _, err := s.Store.RewardUnit(r.Context(), bidOf(r))
	if err != nil {
		return err
	}
	result, err := scoring.GrantBatch(r.Context(), s.Store.Pool, bidOf(r), req.UserIDs, req.Amount, req.Reason, req.RequestKey)
	if errors.Is(err, scoring.ErrGrantRequestConflict) {
		return httpError{http.StatusConflict, err.Error()}
	}
	if err != nil {
		return err
	}
	for i := range result.Entries {
		result.Entries[i].Line = scoring.FormatLogLineWithUnit(result.Entries[i], unit)
	}
	s.Log.Info("일괄 직접 지급", "bid", bidOf(r), "count", result.Count, "amount", result.Amount, "replayed", result.Replayed)
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Server) handleGrantAudience(w http.ResponseWriter, r *http.Request) error {
	source := r.URL.Query().Get("source")
	if source != "topfans" && source != "monthly" && source != "subscribers" {
		return httpError{http.StatusBadRequest, "목록 종류를 확인해 주세요"}
	}
	month := strings.ReplaceAll(r.URL.Query().Get("month"), "-", "")
	if source == "monthly" {
		kst := time.FixedZone("KST", 9*3600)
		if month == "" {
			month = time.Now().In(kst).Format("200601")
		}
		if _, err := time.Parse("200601", month); err != nil || len(month) != 6 || !strings.HasPrefix(month, "20") {
			return httpError{http.StatusBadRequest, "조회 월이 올바르지 않습니다"}
		}
		if month > time.Now().In(kst).Format("200601") {
			return httpError{http.StatusBadRequest, "미래의 월은 조회할 수 없습니다"}
		}
	}
	client := s.SoopAPI
	if client == nil {
		client = soop.NewClient()
	}
	list, err := client.Audience(r.Context(), bidOf(r), source, month)
	if err != nil {
		return httpError{http.StatusBadGateway, "SOOP 목록을 불러오지 못했습니다. 잠시 후 다시 시도해 주세요."}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, list)
	return nil
}
