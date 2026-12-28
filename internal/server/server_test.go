package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tinvest/internal/portfolio"
)

func TestAPITodayMethodNotAllowed(t *testing.T) {
	h := handleAPIToday(Config{Cache: portfolio.NewCache(nil)})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/today", http.NoBody))

	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("код = %d, хотим %d", rec.Code, http.StatusMethodNotAllowed)
	}
}

func TestAPITodayNoData(t *testing.T) {
	// Кеш пуст — отдаём 503, а не пустой/нулевой JSON.
	h := handleAPIToday(Config{Cache: portfolio.NewCache(nil)})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/today", http.NoBody))

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("код = %d, хотим %d", rec.Code, http.StatusServiceUnavailable)
	}
}

func TestSyncRegistryMethodNotAllowed(t *testing.T) {
	h := handleSyncRegistry(Config{Cache: portfolio.NewCache(nil)})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/sync/registry", http.NoBody))

	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("код = %d, хотим %d", rec.Code, http.StatusMethodNotAllowed)
	}
}

func TestSyncRegistryNotConfigured(t *testing.T) {
	// SyncRegistry == nil — реестр не задан, синхронизация недоступна.
	h := handleSyncRegistry(Config{Cache: portfolio.NewCache(nil)})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/sync/registry", http.NoBody))

	if rec.Code != http.StatusBadRequest {
		t.Errorf("код = %d, хотим %d", rec.Code, http.StatusBadRequest)
	}
}

func TestSyncRegistryNoData(t *testing.T) {
	// Реестр задан, но кеш пуст — отдаём 503, а не пишем в файл.
	called := false
	h := handleSyncRegistry(Config{
		Cache:        portfolio.NewCache(nil),
		SyncRegistry: func(context.Context, *portfolio.Snapshot) error { called = true; return nil },
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/sync/registry", http.NoBody))

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("код = %d, хотим %d", rec.Code, http.StatusServiceUnavailable)
	}
	if called {
		t.Error("SyncRegistry не должен вызываться без собранного среза")
	}
}

// brokenSource — брокер, который не отвечает; okSource — живой.
type brokenSource struct{ okSource }

func (brokenSource) Name() string { return "finam" }

func (brokenSource) Portfolio(context.Context) (*portfolio.SourcePortfolio, error) {
	return nil, errors.New("HTTP 401")
}

type okSource struct{}

func (okSource) Name() string { return "tbank" }

func (okSource) Portfolio(context.Context) (*portfolio.SourcePortfolio, error) {
	// Золото: справка по акциям (сеть) для него не запрашивается.
	return &portfolio.SourcePortfolio{Positions: []portfolio.Position{{Ticker: "GLDRUB_TOM"}}}, nil
}

func (okSource) Payouts(context.Context, time.Time) (portfolio.Payouts, error) {
	return portfolio.Payouts{}, nil
}

func TestStaleSourceShown(t *testing.T) {
	cache := portfolio.NewCache(portfolio.NewCollector(nil, okSource{}, brokenSource{}))
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // Run соберёт всё один раз и выйдет
	cache.Run(ctx)

	for path, want := range map[string]string{
		"/api/today": `"stale_sources":[{"name":"Финам","down":true,"payouts_missing":false}]`,
		"/":          "Финам не отвечает: данных нет, суммы неполные",
	} {
		h := handleIndex(Config{Cache: cache})
		if path != "/" {
			h = handleAPIToday(Config{Cache: cache})
		}
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: код %d, в ответе нет %q", path, rec.Code, want)
		}
	}
}
