package web

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
)

// bulkRequest is the body of every /bulk-* endpoint.
type bulkRequest struct {
	IDs []string `json:"ids"`
}

type bulkFailure struct {
	ID    string `json:"id"`
	Error string `json:"error"`
}

// bulkResult reports, per id, whether the action was applied. Both slices
// are always present in the JSON (never null) so clients can read lengths.
type bulkResult struct {
	Succeeded []string      `json:"succeeded"`
	Failed    []bulkFailure `json:"failed"`
}

// runBulk decodes a bulkRequest, applies op to each distinct id in order and
// writes a bulkResult. Each id succeeds or fails on its own: the cron runner
// and on-demand side effects are not transactional, so neither is this.
func (s *Server) runBulk(w http.ResponseWriter, r *http.Request, op func(ctx context.Context, id string) error) {
	var req bulkRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	seen := make(map[string]bool, len(req.IDs))
	ids := make([]string, 0, len(req.IDs))
	for _, id := range req.IDs {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		http.Error(w, "ids must not be empty", http.StatusBadRequest)
		return
	}

	res := bulkResult{Succeeded: []string{}, Failed: []bulkFailure{}}
	for _, id := range ids {
		if err := op(r.Context(), id); err != nil {
			msg := "not found"
			if !errors.Is(err, errNotFound) {
				slog.Error("bulk operation failed", "path", r.URL.Path, "id", id, "error", err)
				msg = "internal error"
			}
			res.Failed = append(res.Failed, bulkFailure{ID: id, Error: msg})
			continue
		}
		res.Succeeded = append(res.Succeeded, id)
	}
	slog.Info("bulk operation", "path", r.URL.Path, "succeeded", len(res.Succeeded), "failed", len(res.Failed))

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(res)
}

func (s *Server) apiBulkEnableSchedules(w http.ResponseWriter, r *http.Request) {
	s.runBulk(w, r, func(ctx context.Context, id string) error {
		_, err := s.setScheduleEnabled(ctx, id, true)
		return err
	})
}

func (s *Server) apiBulkDisableSchedules(w http.ResponseWriter, r *http.Request) {
	s.runBulk(w, r, func(ctx context.Context, id string) error {
		_, err := s.setScheduleEnabled(ctx, id, false)
		return err
	})
}

func (s *Server) apiBulkDeleteSchedules(w http.ResponseWriter, r *http.Request) {
	s.runBulk(w, r, s.deleteScheduleByID)
}

func (s *Server) apiBulkEnableStacks(w http.ResponseWriter, r *http.Request) {
	s.runBulk(w, r, func(ctx context.Context, id string) error {
		_, err := s.setStackEnabled(ctx, id, true)
		return err
	})
}

func (s *Server) apiBulkDisableStacks(w http.ResponseWriter, r *http.Request) {
	s.runBulk(w, r, func(ctx context.Context, id string) error {
		_, err := s.setStackEnabled(ctx, id, false)
		return err
	})
}

func (s *Server) apiBulkDeleteStacks(w http.ResponseWriter, r *http.Request) {
	s.runBulk(w, r, s.deleteStackByID)
}
