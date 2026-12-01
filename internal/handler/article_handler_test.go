package handler_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"backend-assesment/internal/handler"
	"backend-assesment/internal/service"
)

func newUnitTestMux() *http.ServeMux {
	// Service tanpa repo/redis cukup untuk menguji validasi HTTP & routing
	svc := service.NewArticleService(nil, nil)
	h := handler.NewArticleHandler(svc)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	return mux
}

func TestHandler_Healthz(t *testing.T) {
	mux := newUnitTestMux()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()

	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}
}

func TestHandler_InputValidation(t *testing.T) {
	mux := newUnitTestMux()

	tests := []struct {
		name       string
		method     string
		target     string
		body       string
		wantStatus int
	}{
		{
			name:       "POST missing required fields",
			method:     http.MethodPost,
			target:     "/articles",
			body:       `{"author_id":"a1","title":""}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "POST unknown json field rejected",
			method:     http.MethodPost,
			target:     "/articles",
			body:       `{"author_id":"a1","title":"T","body":"B","extra":"x"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "GET negative limit rejected",
			method:     http.MethodGet,
			target:     "/articles?limit=-5",
			body:       "",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "GET malformed cursor rejected",
			method:     http.MethodGet,
			target:     "/articles?cursor=invalid_cursor_value",
			body:       "",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "PATCH empty update body rejected",
			method:     http.MethodPatch,
			target:     "/articles/art-1",
			body:       `{}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "PATCH whitespace-only title rejected",
			method:     http.MethodPatch,
			target:     "/articles/art-1",
			body:       `{"title":"   "}`,
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.target, bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()

			mux.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Errorf("got status %d, want %d (body: %s)", rec.Code, tc.wantStatus, rec.Body.String())
			}

			var errResp map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil || errResp["error"] == "" {
				t.Errorf("expected JSON error message, got %q", rec.Body.String())
			}
		})
	}
}
