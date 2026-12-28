package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"tinvest/internal/portfolio"
)

func TestHealthz(t *testing.T) {
	// synctest — виртуальное время: порог проходит мгновенно.
	synctest.Test(t, func(t *testing.T) {
		h := handleHealthz(Config{Cache: portfolio.NewCache(nil)})
		check := func(code int, want string) {
			t.Helper()
			rec := httptest.NewRecorder()
			h(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", http.NoBody))
			if rec.Code != code || !strings.Contains(rec.Body.String(), want) {
				t.Errorf("код %d, тело %s; ожидалось %d и %s", rec.Code, rec.Body, code, want)
			}
		}
		check(http.StatusOK, `{"status":"ok","problems":[]}`)
		time.Sleep(time.Hour)
		check(http.StatusServiceUnavailable, `"reason":"snapshot_stalled"`)
	})
}
