package portfolio

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// TTL кешей. Лёгкий срез (GetPortfolio) обновляем часто — он и на странице, и в
// реестре. Тяжёлые метаданные (названия, секторы, дивиденды) меняются редко и
// нужны только квартальному срезу, поэтому обновляются на порядок реже. История
// выплат меняется всего несколько раз в год — ей часа тем более достаточно.
const (
	snapshotTTL  = time.Minute
	metaTTL      = time.Hour
	dividendsTTL = time.Hour
	// retryTTL — как часто добирать неполную справку или выплаты.
	retryTTL = 5 * time.Minute
)

// Cache хранит последний срез и метаданные. Из среза читают и веб-страница, и
// задачи по расписанию — в API ходит только фоновое обновление.
type Cache struct {
	col *Collector

	mu      sync.RWMutex
	snap    *Snapshot
	snapAt  time.Time
	snapErr error
	meta    *Meta
	metaAt  time.Time
	divs    Payouts
	divsAt  time.Time
	divsOK  bool

	// Для Health: старт сервиса, последняя попытка собрать срез и её итог по
	// источникам.
	startedAt time.Time
	triedAt   time.Time
	states    []sourceState
}

func NewCache(col *Collector) *Cache {
	return &Cache{col: col, startedAt: time.Now()}
}

// Snapshot возвращает последний срез и время его сбора. Пока ни одного успешного
// сбора не было — ошибку (в т.ч. ошибку последней неудачной попытки).
func (c *Cache) Snapshot() (*Snapshot, time.Time, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.snap == nil {
		if c.snapErr != nil {
			return nil, time.Time{}, c.snapErr
		}
		return nil, time.Time{}, fmt.Errorf("snapshot not collected yet")
	}
	return c.snap, c.snapAt, nil
}

// Meta возвращает последние метаданные. Пока не собраны — ошибку.
func (c *Cache) Meta() (*Meta, time.Time, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.meta == nil {
		return nil, time.Time{}, fmt.Errorf("meta not collected yet")
	}
	return c.meta, c.metaAt, nil
}

// Dividends возвращает полученные за всё время выплаты и время сбора. Пока не
// собраны — ошибку: лучше показать доход без дивидендов, чем нулём.
func (c *Cache) Dividends() (Payouts, time.Time, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.divsOK {
		return Payouts{}, time.Time{}, fmt.Errorf("dividends not collected yet")
	}
	return c.divs, c.divsAt, nil
}

// CompleteDividends — выплаты для записи в реестр: ошибка, если истории хотя бы
// одного источника нет, — income без неё испортил бы ряд.
func (c *Cache) CompleteDividends() (Payouts, error) {
	divs, _, err := c.Dividends()
	if err != nil {
		return Payouts{}, err
	}
	if len(divs.Missing) > 0 {
		return Payouts{}, fmt.Errorf("dividends are incomplete, no data from: %s", strings.Join(divs.Missing, ", "))
	}
	return divs, nil
}

// refreshSnapshot собирает свежий срез. Полную неудачу логирует, но прошлый срез
// не затирает: лучше отдать чуть устаревшие данные, чем ошибку. Возвращает true,
// если появились данные источника, которых раньше не было совсем: тогда справку и
// выплаты надо собрать заново, не дожидаясь часа.
func (c *Cache) refreshSnapshot(ctx context.Context) (appeared bool) {
	s, err := c.col.Snapshot(ctx)

	c.mu.Lock()
	defer c.mu.Unlock()
	c.triedAt, c.states = time.Now(), c.col.lastStates
	if err != nil {
		c.snapErr = err
		slog.ErrorContext(ctx, "snapshot refresh failed", slog.Any("error", err))
		return false
	}
	appeared = c.snap == nil || s.missingSources() < c.snap.missingSources()
	c.snap, c.snapAt, c.snapErr = s, time.Now(), nil
	return appeared
}

// refreshMeta обновляет метаданные по бумагам последнего среза. Без среза
// пропускает попытку — соберёт в следующий раз, когда срез появится.
func (c *Cache) refreshMeta(ctx context.Context) {
	s, _, err := c.Snapshot()
	if err != nil {
		return
	}
	m, err := c.col.Meta(ctx, s)
	if err != nil {
		slog.ErrorContext(ctx, "meta refresh failed", slog.Any("error", err))
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.meta, c.metaAt = m, time.Now()
}

// refreshDividends обновляет сумму выплат. У неответившего источника остаётся
// прошлая сумма — как и со срезом.
func (c *Cache) refreshDividends(ctx context.Context) {
	d := c.col.Dividends(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.divs, c.divsAt, c.divsOK = d, time.Now(), true
}

// retryIncomplete добирает то, чего не хватает: справку, если в ней нет какой-то
// акции среза (сбой или новая покупка), и выплаты, если какой-то источник ещё ни
// разу их не отдал.
func (c *Cache) retryIncomplete(ctx context.Context) {
	if s, _, err := c.Snapshot(); err == nil {
		if m, _, err := c.Meta(); err != nil || m.CheckCovers(s) != nil {
			c.refreshMeta(ctx)
		}
	}
	if _, err := c.CompleteDividends(); err != nil {
		c.refreshDividends(ctx)
	}
}

// Run обновляет срез каждые snapshotTTL, метаданные и дивиденды — каждые свои
// TTL, неполное добирает каждые retryTTL, пока жив ctx. Сразу на старте собирает всё.
func (c *Cache) Run(ctx context.Context) {
	c.refreshSnapshot(ctx)
	c.refreshMeta(ctx)
	c.refreshDividends(ctx)

	snapT := time.NewTicker(snapshotTTL)
	metaT := time.NewTicker(metaTTL)
	divT := time.NewTicker(dividendsTTL)
	retryT := time.NewTicker(retryTTL)
	defer retryT.Stop()
	defer snapT.Stop()
	defer metaT.Stop()
	defer divT.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-snapT.C:
			if c.refreshSnapshot(ctx) {
				c.refreshMeta(ctx)
				c.refreshDividends(ctx)
			}
		case <-retryT.C:
			c.retryIncomplete(ctx)
		case <-metaT.C:
			c.refreshMeta(ctx)
		case <-divT.C:
			c.refreshDividends(ctx)
		}
	}
}
