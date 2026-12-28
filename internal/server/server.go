// Package server поднимает веб-сервер страницы доходности. Данные берёт из кеша
// (пакет portfolio), шаблоны — из пакета web.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"tinvest/internal/portfolio"
	"tinvest/internal/tinvest"
	"tinvest/web"
)

// Config — зависимости веб-сервера.
type Config struct {
	Addr  string
	Cache *portfolio.Cache
	// SyncRegistry записывает текущий срез в реестр доходности. nil — кнопка
	// синхронизации на странице недоступна (реестр не сконфигурирован).
	SyncRegistry func(context.Context, *portfolio.Snapshot) error
	// SyncPortfolio фиксирует текущий срез долей в Портфель.md. nil — кнопка
	// фиксации на странице недоступна (файл долей не сконфигурирован).
	SyncPortfolio func(context.Context, *portfolio.Snapshot, *portfolio.Meta) error
}

// Serve поднимает сервер на cfg.Addr и работает, пока жив ctx.
func Serve(ctx context.Context, cfg Config) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", handleIndex(cfg))
	mux.HandleFunc("/api/today", handleAPIToday(cfg))
	mux.HandleFunc("/sync/registry", handleSyncRegistry(cfg))
	mux.HandleFunc("/sync/portfolio", handleSyncPortfolio(cfg))
	mux.HandleFunc("/healthz", handleHealthz(cfg))

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	//nolint:gosec // shutdownOnDone намеренно берёт свежий контекст: ctx к тому моменту уже отменён
	go shutdownOnDone(ctx, srv)

	slog.InfoContext(ctx, "http server listening", slog.String("addr", cfg.Addr))
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.ErrorContext(ctx, "http server error", slog.Any("error", err))
	}
}

// shutdownOnDone гасит сервер, когда отменяют ctx. Контекст завершения намеренно
// не наследует ctx: тот уже отменён, а на graceful-shutdown нужен свежий дедлайн.
func shutdownOnDone(ctx context.Context, srv *http.Server) {
	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	//nolint:contextcheck // ctx уже отменён; на завершение нужен свежий контекст
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.ErrorContext(shutdownCtx, "http shutdown error", slog.Any("error", err))
	}
}

func handleIndex(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		s, updated, err := cfg.Cache.Snapshot()
		if err != nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = web.Error.Execute(w, err.Error())
			return
		}
		// Метаданные (названия бумаг) — по возможности; их отсутствие не мешает
		// показать доходность. Дивиденды тоже: пока история выплат не собрана,
		// страница покажет доход без них, а через минуту обновится сама.
		m, _, _ := cfg.Cache.Meta()
		divs, _, _ := cfg.Cache.Dividends()

		view := portfolio.BuildYieldView(s, m, divs, updated)
		view.CanSync = cfg.SyncRegistry != nil
		view.CanSyncPortfolio = cfg.SyncPortfolio != nil

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := web.Page.Execute(w, view); err != nil {
			slog.ErrorContext(r.Context(), "render page error", slog.Any("error", err))
		}
	}
}

// num сериализует Dec в JSON-число без float: деньги нигде не проходят через float.
func num(d tinvest.Dec) json.Number { return json.Number(d.String(2)) }

// assetJSON — класс активов в сводке: стоимость и доход за всё время (в рублях).
type assetJSON struct {
	Value json.Number `json:"value"`
	Yield json.Number `json:"yield"`
}

// Классы активов строк состава: по ним виджет раскладывает строки в подменю
// пунктов «Акции», «Золото», «Недвижимость».
const (
	classShares = "shares"
	classGold   = "gold"
	classRealty = "realty"
)

// holdingJSON — одна бумага в составе: класс, тикер, название (если известно),
// стоимость и изменение за сегодня (в рублях).
type holdingJSON struct {
	Class     string      `json:"class"`
	Ticker    string      `json:"ticker"`
	Name      string      `json:"name,omitempty"`
	Value     json.Number `json:"value"`
	DayChange json.Number `json:"day_change"`
}

// todayResponse — сводка «всего за сегодня» для виджета. Все суммы в рублях,
// day_change_pct — в процентах. Проценты долей и доходности виджет считает сам.
type todayResponse struct {
	PortfolioValue json.Number `json:"portfolio_value"` // полная стоимость (с кэшем и облигациями)
	Total          json.Number `json:"total"`           // вложенное в доходные активы: акции + золото + недвижимость
	DayChange      json.Number `json:"day_change"`
	DayChangePct   json.Number `json:"day_change_pct"`
	// Income — курсовая доходность за всё время (акции + золото + недвижимость).
	// Дивиденды и выплаты в неё не входят: они приходят деньгами и в переоценку
	// позиций не попадают.
	Income json.Number `json:"income"`
	// Dividends — полученные за всё время выплаты за вычетом налога: дивиденды,
	// купоны и выплаты по паям фондов. Полный доход = income + dividends; считает
	// потребитель.
	Dividends json.Number `json:"dividends"`
	// Rent — часть dividends: рента по паям фондов недвижимости (realtyFunds).
	// Дивидендами без ренты потребитель считает dividends − rent.
	Rent     json.Number   `json:"rent"`
	Shares   assetJSON     `json:"shares"`
	Gold     assetJSON     `json:"gold"`
	Realty   assetJSON     `json:"realty"`
	Cash     json.Number   `json:"cash"`
	Holdings []holdingJSON `json:"holdings"`
	Updated  string        `json:"updated"`
	// StaleSources — брокеры с устаревшими или неполными данными; поля нет, если всё цело.
	StaleSources []staleSourceJSON `json:"stale_sources,omitempty"`
}

// staleSourceJSON — брокер, данные которого устарели или неполны.
type staleSourceJSON struct {
	Name string `json:"name"`
	// Down — брокер не отвечает; updated — от какого момента его данные, без
	// updated данных нет совсем, и суммы сводки неполные.
	Down    bool   `json:"down"`
	Updated string `json:"updated,omitempty"`
	// PayoutsMissing — нет его истории выплат: dividends и rent занижены.
	PayoutsMissing bool `json:"payouts_missing"`
}

// staleSources переводит проблемы источников в JSON-вид; пусто, если всё цело.
func staleSources(issues []portfolio.SourceIssue) []staleSourceJSON {
	res := make([]staleSourceJSON, 0, len(issues))
	for i := range issues {
		is := &issues[i]
		stale := staleSourceJSON{Name: is.Title, Down: is.Down, PayoutsMissing: is.PayoutsMissing}
		if !is.At.IsZero() {
			stale.Updated = is.At.Format(time.RFC3339)
		}
		res = append(res, stale)
	}
	return res
}

// handleAPIToday отдаёт JSON-сводку из кеша: полная стоимость портфеля, изменение
// за сегодня, доход за всё время, разбивка по классам и состав. Без авторизации,
// как и страница; источник — тот же лёгкий срез (названия бумаг — из часового кеша).
func handleAPIToday(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		s, updated, err := cfg.Cache.Snapshot()
		if err != nil {
			http.Error(w, "data not ready: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		// Названия по возможности; их отсутствие не мешает отдать сводку.
		m, _, _ := cfg.Cache.Meta()
		// Дивиденды тоже по возможности: пока история выплат не собрана, отдаём
		// ноль — сводка без них полезнее, чем ошибка.
		divs, _, _ := cfg.Cache.Dividends()

		resp := todayResponse{
			PortfolioValue: num(s.PortfolioValue),
			Total:          num(s.Total),
			DayChange:      num(s.DayChange),
			DayChangePct:   num(s.DayChangePct),
			Income:         num(s.Yield()),
			Dividends:      num(divs.Total),
			Rent:           num(divs.Rent),
			Shares:         assetJSON{Value: num(s.Shares), Yield: num(s.StockYield)},
			Gold:           assetJSON{Value: num(s.Gold), Yield: num(s.GoldYield)},
			Realty:         assetJSON{Value: num(s.Realty), Yield: num(s.RealtyYield)},
			Cash:           num(s.Cash),
			Holdings:       make([]holdingJSON, 0, len(s.Holdings)+len(s.RealtyHoldings)+1),
			Updated:        updated.Format(time.RFC3339),
			StaleSources:   staleSources(portfolio.SourceIssues(s, divs)),
		}
		add := func(class string, hs []portfolio.Holding) {
			for _, h := range hs {
				ticker, name := portfolio.HoldingLabel(&h, m)
				resp.Holdings = append(resp.Holdings, holdingJSON{
					Class:     class,
					Ticker:    ticker,
					Name:      name,
					Value:     num(h.Value),
					DayChange: num(h.DayChange),
				})
			}
		}
		add(classShares, s.Holdings)
		add(classRealty, s.RealtyHoldings)
		// Золото — отдельной строкой состава, как в таблице на странице.
		if !s.Gold.IsZero() {
			resp.Holdings = append(resp.Holdings, holdingJSON{
				Class:     classGold,
				Ticker:    "GLDRUB_TOM",
				Name:      "Золото",
				Value:     num(s.Gold),
				DayChange: num(s.GoldDayChange),
			})
		}

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			slog.ErrorContext(r.Context(), "render api today error", slog.Any("error", err))
		}
	}
}

// healthResponse — ответ /healthz.
type healthResponse struct {
	Status   string              `json:"status"` // ok | fail
	Problems []healthProblemJSON `json:"problems"`
}

// healthProblemJSON — одна проблема. Текста ошибки тут нет намеренно: ручка без
// авторизации, подробности — в логе.
type healthProblemJSON struct {
	Reason string `json:"reason"` // token_rejected | source_down | snapshot_stalled
	Source string `json:"source,omitempty"`
	Since  string `json:"since"`
}

// handleHealthz отдаёт 200, если данные обновляются, и 503 со списком проблем,
// если нет. Для внешнего мониторинга; перезапуск контейнера эти проблемы не лечит.
func handleHealthz(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		resp := healthResponse{Status: "ok", Problems: []healthProblemJSON{}}
		code := http.StatusOK
		for _, p := range cfg.Cache.Health(time.Now()) {
			resp.Status, code = "fail", http.StatusServiceUnavailable
			resp.Problems = append(resp.Problems, healthProblemJSON{
				Reason: string(p.Reason), Source: p.Title, Since: p.Since.Format(time.RFC3339),
			})
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(code)
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			slog.ErrorContext(r.Context(), "render healthz error", slog.Any("error", err))
		}
	}
}

// handleSyncRegistry по кнопке на странице дописывает текущий срез в реестр.
func handleSyncRegistry(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if cfg.SyncRegistry == nil {
			http.Error(w, "registry file is not configured (TINVEST_REGISTRY_FILE)", http.StatusBadRequest)
			return
		}
		s, _, err := cfg.Cache.Snapshot()
		if err != nil {
			http.Error(w, "data not ready: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		if err := cfg.SyncRegistry(r.Context(), s); err != nil {
			slog.ErrorContext(r.Context(), "registry sync error", slog.Any("error", err))
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte("written to registry for " + s.Date.Format("2006-01-02")))
	}
}

// handleSyncPortfolio по кнопке на странице фиксирует текущий срез долей в
// Портфель.md. Нужен и лёгкий срез, и метаданные (названия/секторы).
func handleSyncPortfolio(cfg Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if cfg.SyncPortfolio == nil {
			http.Error(w, "portfolio file is not configured (TINVEST_PORTFOLIO_FILE)", http.StatusBadRequest)
			return
		}
		s, _, err := cfg.Cache.Snapshot()
		if err != nil {
			http.Error(w, "data not ready: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		m, _, err := cfg.Cache.Meta()
		if err != nil {
			http.Error(w, "meta not ready: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		if err := cfg.SyncPortfolio(r.Context(), s, m); err != nil {
			slog.ErrorContext(r.Context(), "portfolio sync error", slog.Any("error", err))
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte("portfolio slice written for " + s.ColumnDate()))
	}
}
