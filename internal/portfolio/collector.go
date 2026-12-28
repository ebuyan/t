package portfolio

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"tinvest/internal/tinvest"
)

// Collector собирает срез из всех источников (брокеров) и справку по акциям.
//
// Источники независимы: сбой одного не мешает обновить остальные. Вместо
// упавшего берутся его последние удачные данные, а срез помечается пробелом
// (Snapshot.Gaps). Snapshot и Dividends вызывает только фоновый цикл Cache.Run,
// по одному, поэтому последние данные хранятся без мьютекса.
type Collector struct {
	sources []Source
	// ref — справочник акций (названия, секторы, дивидендная доходность) для
	// любой бумаги Мосбиржи, где бы она ни лежала.
	ref shareRef

	// Последние удачные данные источников, по индексу в sources.
	parts   []lastGood[*SourcePortfolio]
	payouts []lastGood[Payouts]
	// lastStates — итог опроса источников при последнем Snapshot, для Health.
	lastStates []sourceState
}

// lastGood — последние удачно полученные данные источника. Нулевое at — удачи
// с запуска ещё не было.
type lastGood[T any] struct {
	data T
	at   time.Time
}

// SourceGap — источник, который не ответил при сборе среза.
type SourceGap struct {
	// Source — имя источника (Source.Name).
	Source string
	// At — от какого момента взяты его данные. Нулевое — данных нет совсем, и
	// суммы среза неполные.
	At time.Time
}

// NewCollector создаёт сборщик по списку источников. ref — клиент T-Invest API для
// справки по акциям.
func NewCollector(ref shareRef, sources ...Source) *Collector {
	return &Collector{
		sources: sources,
		ref:     ref,
		parts:   make([]lastGood[*SourcePortfolio], len(sources)),
		payouts: make([]lastGood[Payouts], len(sources)),
	}
}

// fetchAll опрашивает источники параллельно (зависший не съедает время
// остальных) и обновляет last у ответивших. Возвращает ошибки по индексу источника.
func fetchAll[T any](sources []Source, last []lastGood[T], fetch func(Source) (T, error)) []error {
	errs := make([]error, len(sources))
	var wg sync.WaitGroup
	for i, src := range sources {
		wg.Go(func() {
			data, err := fetch(src)
			if err != nil {
				errs[i] = fmt.Errorf("%s: %w", src.Name(), err)
				return
			}
			last[i] = lastGood[T]{data: data, at: time.Now()}
		})
	}
	wg.Wait()
	return errs
}

// Snapshot собирает лёгкий срез по всем источникам. Ошибка — только если позиций
// нет ни от одного источника; иначе сбои видны в Snapshot.Gaps.
func (c *Collector) Snapshot(ctx context.Context) (*Snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()

	errs := fetchAll(c.sources, c.parts, func(src Source) (*SourcePortfolio, error) {
		return src.Portfolio(ctx)
	})
	c.lastStates = c.states(errs)

	now := time.Now()
	parts := make([]*SourcePortfolio, 0, len(c.sources))
	var gaps []SourceGap
	missing, hasPositions := false, false
	for i, src := range c.sources {
		last := c.parts[i]
		part := last.data
		if errs[i] != nil {
			logSourceError(ctx, "source refresh failed", src, last.at, errs[i])
			gaps = append(gaps, SourceGap{Source: src.Name(), At: last.at})
			if last.at.IsZero() {
				missing = true
				continue
			}
			if !sameDay(last.at, now) {
				part = withoutDayChange(part)
			}
		}
		hasPositions = hasPositions || len(part.Positions) > 0
		parts = append(parts, part)
	}
	// Один накопительный счёт из конфига — ещё не портфель.
	if missing && !hasPositions {
		return nil, errors.Join(errs...)
	}
	s := buildSnapshot(now, parts)
	s.Gaps = gaps
	return s, nil
}

// Dividends собирает полученные за всё время выплаты по всем источникам. Долгая
// история, поэтому отдельно от среза. Источники, чьих выплат нет совсем, — в
// Payouts.Missing.
func (c *Collector) Dividends(ctx context.Context) Payouts {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	now := time.Now()
	var total Payouts
	errs := fetchAll(c.sources, c.payouts, func(src Source) (Payouts, error) {
		return src.Payouts(ctx, now)
	})
	for i, src := range c.sources {
		last := c.payouts[i]
		if errs[i] != nil {
			logSourceError(ctx, "source payouts refresh failed", src, last.at, errs[i])
		}
		if last.at.IsZero() {
			total.Missing = append(total.Missing, src.Name())
			continue
		}
		sum := total.Add(last.data)
		sum.Missing = total.Missing
		total = sum
	}
	return total
}

// Meta собирает справку по акциям среза (дорого: ShareBy + GetDividends на
// бумагу). Заодно предупреждает о позициях вне классов — раз в час, а не на
// каждом минутном срезе.
func (c *Collector) Meta(ctx context.Context, s *Snapshot) (*Meta, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if len(s.Unclassified) > 0 {
		slog.WarnContext(ctx, "positions outside asset classes, counted only in portfolio value",
			slog.Any("tickers", s.Unclassified))
	}
	return collectMeta(ctx, c.ref, s.Holdings)
}

// logSourceError пишет сбой источника и то, чем он закрыт: данными за at или ничем.
func logSourceError(ctx context.Context, msg string, src Source, at time.Time, err error) {
	attrs := []any{slog.String("source", src.Name()), slog.Any("error", err)}
	if !at.IsZero() {
		attrs = append(attrs, slog.Time("using_data_from", at))
	}
	slog.ErrorContext(ctx, msg, attrs...)
}

// withoutDayChange — копия вклада без изменения за день: у данных за прошлый день
// оно вчерашнее и в «за сегодня» попасть не должно.
func withoutDayChange(p *SourcePortfolio) *SourcePortfolio {
	res := *p
	res.DayChange = tinvest.Dec{}
	res.Positions = append([]Position(nil), p.Positions...)
	for i := range res.Positions {
		res.Positions[i].DayChange = tinvest.Dec{}
	}
	return &res
}

func sameDay(a, b time.Time) bool {
	return a.Format(time.DateOnly) == b.Format(time.DateOnly)
}

// CheckRecordable — можно ли писать срез в файлы волта: данные всех источников
// должны быть за день среза. Для показа устаревшие и неполные данные годятся, но
// в реестре и таблицах долей они остались бы навсегда.
func (s *Snapshot) CheckRecordable() error {
	var bad []string
	for _, g := range s.Gaps {
		switch {
		case g.At.IsZero():
			bad = append(bad, g.Source+" (no data)")
		case !sameDay(g.At, s.Date):
			bad = append(bad, g.Source+" (data from "+g.At.Format("2006-01-02 15:04")+")")
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("snapshot is not recordable, stale sources: %s", strings.Join(bad, ", "))
	}
	return nil
}

// missingSources — сколько источников не дали данных совсем.
func (s *Snapshot) missingSources() int {
	n := 0
	for _, g := range s.Gaps {
		if g.At.IsZero() {
			n++
		}
	}
	return n
}
