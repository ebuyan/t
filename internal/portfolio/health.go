package portfolio

import (
	"time"

	"tinvest/internal/finam"
	"tinvest/internal/tinvest"
)

// Пороги, после которых сбой считается проблемой. Финам каждую ночь около 05:55
// лежит минут десять — об этом сообщать незачем.
const (
	// tokenGrace — отвергнутый токен сам не оживёт, ждём лишь пару повторов.
	tokenGrace = 3 * time.Minute
	// sourceGrace — прочие сбои источника: сеть, 5xx, лимиты.
	sourceGrace = 30 * time.Minute
	// refreshGrace — сколько фоновый цикл может не пытаться собрать срез. Срез,
	// справка и выплаты идут в нём подряд, с таймаутами до 8 минут в сумме.
	refreshGrace = 15 * time.Minute
)

// HealthReason — код проблемы для внешнего мониторинга.
type HealthReason string

const (
	ReasonTokenRejected   HealthReason = "token_rejected"   // API не принимает токен
	ReasonSourceDown      HealthReason = "source_down"      // источник не отвечает
	ReasonSnapshotStalled HealthReason = "snapshot_stalled" // фоновое обновление встало
)

// HealthProblem — одна проблема сервиса.
type HealthProblem struct {
	Reason HealthReason
	// Title — название источника; пусто, если проблема не в источнике.
	Title string
	// Since — от какого момента последние удачные данные (или старт сервиса, если
	// удачи ещё не было).
	Since time.Time
}

// sourceState — итог последнего опроса источника.
type sourceState struct {
	name          string
	ok            bool
	tokenRejected bool
	lastOK        time.Time // нулевое — удачи с запуска не было
}

// states — состояние источников после сбора среза с ошибками errs.
func (c *Collector) states(errs []error) []sourceState {
	res := make([]sourceState, 0, len(c.sources))
	for i, src := range c.sources {
		res = append(res, sourceState{
			name:          src.Name(),
			ok:            errs[i] == nil,
			tokenRejected: finam.IsUnauthorized(errs[i]) || tinvest.IsUnauthorized(errs[i]),
			lastOK:        c.parts[i].at,
		})
	}
	return res
}

// Health возвращает проблемы сервиса на момент now; пусто — всё в порядке. В API
// не ходит: смотрит на итог последнего фонового обновления.
func (c *Cache) Health(now time.Time) []HealthProblem {
	c.mu.RLock()
	defer c.mu.RUnlock()

	var problems []HealthProblem
	if since := orStart(c.triedAt, c.startedAt); now.Sub(since) >= refreshGrace {
		problems = append(problems, HealthProblem{Reason: ReasonSnapshotStalled, Since: since})
	}
	for _, st := range c.states {
		if st.ok {
			continue
		}
		p := HealthProblem{Reason: ReasonSourceDown, Title: sourceTitle(st.name), Since: orStart(st.lastOK, c.startedAt)}
		grace := sourceGrace
		if st.tokenRejected {
			p.Reason, grace = ReasonTokenRejected, tokenGrace
		}
		if now.Sub(p.Since) >= grace {
			problems = append(problems, p)
		}
	}
	return problems
}

// orStart — t, а если его ещё не было, момент старта.
func orStart(t, start time.Time) time.Time {
	if t.IsZero() {
		return start
	}
	return t
}
